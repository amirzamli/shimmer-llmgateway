package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	neturl "net/url"
	"slices"
	"strings"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
	"github.com/amirzamli/shimmer-llmgateway/internal/oauth"
	"github.com/amirzamli/shimmer-llmgateway/internal/plugins"
	"github.com/amirzamli/shimmer-llmgateway/internal/secrets"
)

type route struct {
	inst           *config.Instance
	template       *config.Template
	style          string
	model          string
	alias          string
	provider       string
	reasoning      string
	reasoningKnown bool
	decision       bool
}

func effectiveStyle(tmpl *config.Template, model string) string {
	if s, ok := tmpl.ModelStyles[model]; ok {
		return s
	}
	return tmpl.Style
}

func reasoningCapabilityKnown(tmpl *config.Template, model string) bool {
	_, ok := tmpl.ReasoningOptions(model)
	return ok
}

// buildUpstream constructs the outbound provider request: rewrites model and
// reasoning_effort policy, translates the body for anthropic/responses styles,
// resolves auth (OAuth or API key), and sets session/identity headers.
func (s *Server) buildUpstream(ctx context.Context, cfg *config.Config, rt *route, body []byte, sessionID string, inbound *http.Request) (*http.Request, []byte, error) {
	upstreamBody := body
	sent, ok := modelField(body)
	reasoning := rt.reasoning
	stripReasoning := false
	if rt.reasoningKnown {
		options, _ := rt.template.ReasoningOptions(rt.model)
		stripReasoning = true
		if reasoning == "" || !slices.Contains(options, reasoning) {
			reasoning = ""
		}
	}
	if !ok || sent != rt.model || reasoning != "" || stripReasoning {
		rewritten, err := rewriteModelAndReasoningPolicy(body, rt.model, reasoning, stripReasoning)
		if err != nil {
			return nil, nil, err
		}
		upstreamBody = rewritten
	}

	style := rt.style
	if style == "" {
		style = effectiveStyle(rt.template, rt.model)
	}
	if rt.template.OAuth && (rt.template.BaseURL != config.ChatGPTCodexBaseURL || style != config.StyleResponses || rt.template.SessionHeader != config.ChatGPTCodexSessionHeader) {
		return nil, nil, errOAuthEndpoint
	}
	anthropic := style == config.StyleAnthropic
	responses := style == config.StyleResponses
	if anthropic {
		translated, err := translateOpenAIToAnthropic(upstreamBody, s.logger)
		if err != nil {
			return nil, nil, err
		}
		upstreamBody = translated
	} else if responses {
		translated, err := translateChatToResponses(upstreamBody, sessionID, rt.template.OAuth)
		if err != nil {
			return nil, nil, err
		}
		upstreamBody = translated
	}

	url := strings.TrimRight(rt.template.BaseURL, "/")
	switch {
	case rt.decision:
		if rt.template.DecisionPath != "" {
			base, err := neturl.Parse(url)
			if err != nil {
				return nil, nil, err
			}
			base.Path = rt.template.DecisionPath
			base.RawPath, base.RawQuery, base.Fragment = "", "", ""
			url = base.String()
		} else if style == config.StyleSystemOne {
			url += "/systemone"
		} else {
			url += "/decisions"
		}
	case anthropic:
		url += "/messages"
	case responses:
		url += "/responses"
	default:
		url += "/chat/completions"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(upstreamBody))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	var oauthCred *secrets.OAuthCredential
	if rt.template.OAuth {
		cred, err := s.oauth.Credential(ctx, rt.inst.Alias)
		if err != nil {
			return nil, nil, err
		}
		oauthCred = &cred
	} else {
		key, err := s.resolvedKey(cfg, rt.inst)
		if err != nil {
			return nil, nil, err
		}
		if key != "" {
			if anthropic {
				req.Header.Set("x-api-key", key)
			} else {
				req.Header.Set("Authorization", "Bearer "+key)
			}
		}
	}
	if anthropic {
		req.Header.Set("anthropic-version", anthropicVersionHeader)
		if bodyHasThinking(upstreamBody) {
			req.Header.Set("anthropic-beta", anthropicThinkingBetaHeader)
		}
	}
	if h := rt.template.SessionHeader; h != "" && sessionID != "" {
		req.Header.Set(h, sessionID)
	}
	ua := config.UserAgent
	if v := inbound.UserAgent(); v != "" {
		ua = v
	}
	req.Header.Set("User-Agent", ua)
	for _, h := range sortedMapKeys(rt.template.IdentityHeaders) {
		v := rt.template.IdentityHeaders[h]
		if cv := inbound.Header.Get(h); cv != "" {
			v = cv
		}
		req.Header.Set(h, v)
	}
	// Apply OAuth headers last so client-supplied headers can never override them.
	if oauthCred != nil {
		req.Header.Del("Authorization")
		req.Header.Del("ChatGPT-Account-Id")
		req.Header.Del("x-openai-internal-codex-residency")
		req.Header.Del("Originator")
		req.Header.Set("Authorization", "Bearer "+oauthCred.AccessToken)
		if oauthCred.AccountID != "" {
			req.Header.Set("ChatGPT-Account-Id", oauthCred.AccountID)
		}
		if residency := oauth.ComputeResidency(oauthCred.AccessToken); residency != "" {
			req.Header.Set("x-openai-internal-codex-residency", residency)
		}
		req.Header.Set("Originator", oauth.Originator)
	}
	return req, upstreamBody, nil
}

func (s *Server) buildChain(cfg *config.Config, inst *config.Instance) (*plugins.Chain, error) {
	return s.buildProtocolChain(cfg, inst, false)
}

func (s *Server) buildChainForRoute(cfg *config.Config, rt *route) (*plugins.Chain, error) {
	return s.buildProtocolChain(cfg, rt.inst, rt.decision)
}

func (s *Server) buildProtocolChain(cfg *config.Config, inst *config.Instance, decision bool) (*plugins.Chain, error) {
	reqNames, respNames := inst.EffectivePlugins(cfg)
	chain := plugins.NewChain()
	for _, name := range reqNames {
		if decision && (name == "sanitize_tools" || name == "fill_reasoning_content") {
			continue
		}
		p, err := plugins.Build(name, plugins.Options{Config: cfg.PluginConfig(name)})
		if err != nil {
			return nil, err
		}
		chain.AddRequest(p)
	}
	for _, name := range respNames {
		p, err := plugins.Build(name, plugins.Options{Config: cfg.PluginConfig(name)})
		if err != nil {
			return nil, err
		}
		if plugins.IsRequestOnly(p) {
			continue
		}
		chain.AddResponse(p)
	}
	return chain, nil
}

func (s *Server) filterRequestBody(ctx context.Context, chain *plugins.Chain, body []byte) ([]byte, error) {
	if !chain.HasRequest() {
		return body, nil
	}
	req := &plugins.Request{Body: body}
	if err := chain.FilterRequest(ctx, req); err != nil {
		return nil, err
	}
	return req.Body, nil
}

func (s *Server) writePluginFilterError(w http.ResponseWriter, err error) {
	if errors.Is(err, plugins.ErrBlocked) {
		s.writeError(w, http.StatusBadRequest, "BLOCKED", err.Error())
		return
	}
	s.writeError(w, http.StatusInternalServerError, "PLUGIN_ERROR", "request plugin failed: "+err.Error())
}

func (s *Server) writeBuildUpstreamError(w http.ResponseWriter, err error) {
	if errors.Is(err, errOAuthNotConfigured) {
		s.writeError(w, http.StatusInternalServerError, "CONFIG_ERROR", err.Error())
		return
	}
	if errors.Is(err, oauth.ErrOperationStale) {
		s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "oauth operation was superseded")
		return
	}
	var oe *oauth.Error
	if errors.As(err, &oe) {
		s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "upstream request failed: "+err.Error())
		return
	}
	s.writeError(w, http.StatusInternalServerError, "CONFIG_ERROR", err.Error())
}

func (s *Server) resolvedKey(cfg *config.Config, inst *config.Instance) (string, error) {
	env := inst.EffectiveAPIKeyEnv(cfg)
	key, ok := s.secrets.ResolveKey(env, inst.Alias)
	if ok {
		return key, nil
	}
	if env != "" {
		return "", fmt.Errorf("api key not set for instance %q (expected env var %s or a stored key)", inst.Alias, env)
	}
	return "", nil
}

func translateUpstreamBody(style string, status int, body []byte) []byte {
	switch style {
	case config.StyleAnthropic:
		if status >= 400 {
			return translateAnthropicError(body)
		}
		translated, err := translateAnthropicToOpenAI(body)
		if err != nil {
			return body
		}
		return translated
	case config.StyleResponses:
		if status >= 400 {
			return body
		}
		return translateResponsesToChatCompletion(body)
	default:
		return body
	}
}

func modelField(body []byte) (string, bool) {
	var m struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return "", false
	}
	return m.Model, true
}

func rewriteModel(body []byte, model string) ([]byte, error) {
	return rewriteModelAndReasoningPolicy(body, model, "", false)
}

func rewriteModelAndReasoning(body []byte, model, reasoning string) ([]byte, error) {
	return rewriteModelAndReasoningPolicy(body, model, reasoning, false)
}

func rewriteModelAndReasoningPolicy(body []byte, model, reasoning string, stripReasoning bool) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	b, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	m["model"] = b
	if stripReasoning {
		delete(m, "reasoning_effort")
	}
	if reasoning != "" {
		rb, err := json.Marshal(reasoning)
		if err != nil {
			return nil, err
		}
		m["reasoning_effort"] = rb
	}
	return json.Marshal(m)
}
