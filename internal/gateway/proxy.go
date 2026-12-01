package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
	"github.com/amirzamli/shimmer-llmgateway/internal/plugins"
	"github.com/amirzamli/shimmer-llmgateway/internal/store"
)

type chatRequest struct {
	Model  string `json:"model"`
	Stream *bool  `json:"stream"`
}

// clientSurface decouples the shared completion pipeline from the inbound
// client surface (chat completions vs Responses shim).
type clientSurface struct {
	endpoint    string
	requestJSON []byte
	shapeClient func([]byte) []byte
	newEmitter  func(w http.ResponseWriter, source EmitterSource, filter EmitterFilter) Emitter
}

func identityBody(b []byte) []byte { return b }

// resolveChatRoute resolves model for chat/responses requests and rejects
// decision-only models.
func (s *Server) resolveChatRoute(ctx context.Context, cfg *config.Config, requestedModel string) (*route, error) {
	inst, model, err := cfg.Resolve(requestedModel)
	if err != nil {
		return nil, err
	}
	aliasKey := requestedModel
	if i := strings.IndexByte(requestedModel, '/'); i >= 0 {
		aliasKey = requestedModel[i+1:]
	}
	tmpl := cfg.Templates[inst.Template]
	style := effectiveStyle(tmpl, model)
	if config.IsDecisionStyle(style) {
		return nil, errDecisionModelOnChat
	}
	if catalog, ok := s.liveProviderCatalog(ctx, cfg, inst); ok {
		if discovered, exists := catalog.styles[model]; exists {
			style = discovered
		}
	}
	if config.IsDecisionStyle(style) || s.isDiscoveredDecisionModel(cfg, inst, model) {
		return nil, errDecisionModelOnChat
	}
	return &route{
		inst:           inst,
		template:       tmpl,
		style:          style,
		model:          model,
		alias:          inst.Alias,
		provider:       tmpl.Name,
		reasoning:      inst.EffectiveReasoning(aliasKey),
		reasoningKnown: reasoningCapabilityKnown(tmpl, model),
	}, nil
}

var errDecisionModelOnChat = errors.New("decision models require POST /v1/decisions")

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	cfg := s.cfg.Get()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "read body: "+err.Error())
		return
	}
	var parsed chatRequest
	if err := json.Unmarshal(body, &parsed); err != nil {
		s.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid request body: "+err.Error())
		return
	}
	rt, err := s.resolveChatRoute(r.Context(), cfg, parsed.Model)
	if err != nil {
		s.writeResolveError(w, err)
		return
	}

	sessionID := store.NormalizeSessionID(sessionIDFromRequest(r))
	w.Header().Set("X-Gateway-Session-Id", sessionID)
	requestID := store.NewID()

	if parsed.Stream != nil && *parsed.Stream {
		s.handleStream(w, r, cfg, rt, body, sessionID, requestID, start, clientSurface{
			endpoint:    endpoint,
			requestJSON: body,
		})
		return
	}
	s.handleNonStream(w, r, cfg, rt, body, sessionID, requestID, start, clientSurface{
		endpoint:    endpoint,
		requestJSON: body,
		shapeClient: identityBody,
	})
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	cfg := s.cfg.Get()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeResponsesError(w, http.StatusBadRequest, "invalid_request_error", "", "read body: "+err.Error())
		return
	}
	req, err := parseResponsesRequest(body)
	if err != nil {
		s.writeResponsesError(w, http.StatusBadRequest, "invalid_request_error", "", "invalid request body: "+err.Error())
		return
	}
	if param, msg := validateResponsesRequest(req); param != "" {
		s.writeResponsesError(w, http.StatusBadRequest, "invalid_request_error", param, msg)
		return
	}

	rt, err := s.resolveChatRoute(r.Context(), cfg, req.Model)
	if err != nil {
		s.writeResponsesError(w, http.StatusBadRequest, "invalid_request_error", "model", err.Error())
		return
	}

	sessionID := sessionIDFromRequest(r)
	if sessionID == "" && req.PromptCacheKey != "" {
		sessionID = "responses-" + req.PromptCacheKey
	}
	sessionID = store.NormalizeSessionID(sessionID)
	w.Header().Set("X-Gateway-Session-Id", sessionID)

	requestID := store.NewID()
	respID := "resp_" + store.NewID()

	var skippedTools []string
	for _, t := range req.Tools {
		if t.Type != "" && t.Type != "function" {
			skippedTools = append(skippedTools, t.Type)
		}
	}
	if len(skippedTools) > 0 {
		s.logger.Warn("responses_unsupported_tool_skipped", map[string]any{
			"request_id": requestID,
			"types":      skippedTools,
		})
	}

	var skippedParts []string
	if len(req.Input) > 0 && string(req.Input) != "null" {
		var items []responsesItem
		if err := json.Unmarshal(req.Input, &items); err == nil {
			for _, item := range items {
				switch item.Type {
				case "", "message":
					skippedParts = append(skippedParts, responsesSkippedPartTypes(item.Content)...)
				case "function_call_output":
					skippedParts = append(skippedParts, responsesSkippedPartTypes(item.Output)...)
				}
			}
		}
	}
	if len(skippedParts) > 0 {
		s.logger.Warn("responses_unsupported_part_skipped", map[string]any{
			"request_id": requestID,
			"types":      skippedParts,
		})
	}

	chatBody, err := translateResponsesToChat(req)
	if err != nil {
		s.writeResponsesError(w, http.StatusBadRequest, "invalid_request_error", "", err.Error())
		return
	}

	if req.Stream != nil && *req.Stream {
		s.handleStream(w, r, cfg, rt, chatBody, sessionID, requestID, start, clientSurface{
			endpoint:    responsesEndpoint,
			requestJSON: body,
			newEmitter:  newResponsesStreamEmitter(respID, rt.model),
		})
		return
	}
	s.handleNonStream(w, r, cfg, rt, chatBody, sessionID, requestID, start, clientSurface{
		endpoint:    responsesEndpoint,
		requestJSON: body,
		shapeClient: func(b []byte) []byte { return chatCompletionToResponse(respID, b) },
	})
}

func (s *Server) handleResponsesGet(w http.ResponseWriter, r *http.Request) {
	s.writeResponsesError(w, http.StatusNotFound, "invalid_request_error", "", "response retrieval is not supported: this gateway is stateless")
}

func (s *Server) writeResolveError(w http.ResponseWriter, err error) {
	s.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
}

func newCaptureRecord(rt *route, sf clientSurface, chain *plugins.Chain, sentBody []byte, sessionID, requestID string, start time.Time, statusCode int) *store.CaptureRecord {
	return &store.CaptureRecord{
		ID:                  requestID,
		SessionID:           sessionID,
		CreatedAt:           start,
		Alias:               rt.alias,
		Provider:            rt.provider,
		ProviderBaseURL:     rt.template.BaseURL,
		Model:               rt.model,
		Endpoint:            sf.endpoint,
		DurationMS:          durationMS(start),
		StatusCode:          statusCode,
		RequestJSON:         sf.requestJSON,
		RequestFilteredJSON: requestFilteredBody(chain, sentBody),
		UpstreamRequestJSON: sentBody,
		PluginsApplied:      chain.Applied(),
	}
}

func (s *Server) handleNonStream(w http.ResponseWriter, r *http.Request, cfg *config.Config, rt *route, body []byte, sessionID, requestID string, start time.Time, sf clientSurface) {
	chain, err := s.buildChainForRoute(cfg, rt)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "CONFIG_ERROR", err.Error())
		return
	}
	forwardedBody, err := s.filterRequestBody(r.Context(), chain, body)
	if err != nil {
		s.writePluginFilterError(w, err)
		return
	}

	req, sentBody, err := s.buildUpstream(r.Context(), cfg, rt, forwardedBody, sessionID, r)
	if err != nil {
		s.writeBuildUpstreamError(w, err)
		return
	}
	client := s.nonStreamClient
	if client == nil {
		client = s.client
	}
	rsp, err := client.Do(req)
	if err != nil {
		rec := upstreamErrorRecord(rt, sf, requestFilteredBody(chain, sentBody), sentBody, sessionID, requestID, start, err, chain.Applied())
		s.captureFor(rt, rec)
		s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "upstream request failed: "+err.Error())
		return
	}
	if rt.template.OAuth {
		s.handleCodexNonStreamResponse(w, r, rt, chain, sentBody, sessionID, requestID, start, sf, rsp)
		return
	}
	respBody, readErr := io.ReadAll(rsp.Body)
	rsp.Body.Close()
	if readErr != nil {
		rec := upstreamErrorRecord(rt, sf, requestFilteredBody(chain, sentBody), sentBody, sessionID, requestID, start, readErr, chain.Applied())
		s.captureFor(rt, rec)
		s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "upstream read failed: "+readErr.Error())
		return
	}
	respBody = translateUpstreamBody(rt.style, rsp.StatusCode, respBody)

	rec := newCaptureRecord(rt, sf, chain, sentBody, sessionID, requestID, start, rsp.StatusCode)
	clientBody := respBody
	if rsp.StatusCode >= 400 {
		rec.Error = providerError(rsp.StatusCode, respBody)
		if rt.decision {
			rec.ResponseJSON = respBody
		}
	} else {
		rec.FinishReason, rec.Usage = parseCompletionMeta(respBody)
		rec.ResponseJSON = respBody
		if chain.HasResponse() {
			respDomain := &plugins.Response{Body: respBody}
			if err := chain.FilterResponse(r.Context(), respDomain); err != nil {
				s.logger.Error("response_plugin_failed", map[string]any{"session_id": sessionID, "error": err.Error()})
			} else {
				rec.ResponseFilteredJSON = respDomain.Body
				clientBody = respDomain.Body
			}
		}
		clientBody = sf.shapeClient(clientBody)
	}
	s.passthrough(w, rsp, clientBody)
	s.captureFor(rt, rec)
}

// handleCodexNonStreamResponse buffers the streaming-only ChatGPT Codex
// response and reassembles it for non-streaming clients.
func (s *Server) handleCodexNonStreamResponse(w http.ResponseWriter, r *http.Request, rt *route, chain *plugins.Chain, sentBody []byte, sessionID, requestID string, start time.Time, sf clientSurface, rsp *http.Response) {
	defer rsp.Body.Close()
	if rsp.StatusCode >= 400 {
		respBody, err := io.ReadAll(rsp.Body)
		if err != nil {
			rec := upstreamErrorRecord(rt, sf, requestFilteredBody(chain, sentBody), sentBody, sessionID, requestID, start, err, chain.Applied())
			s.captureFor(rt, rec)
			s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "upstream read failed: "+err.Error())
			return
		}
		rec := newCaptureRecord(rt, sf, chain, sentBody, sessionID, requestID, start, rsp.StatusCode)
		rec.Error = providerError(rsp.StatusCode, respBody)
		s.passthrough(w, rsp, respBody)
		s.captureFor(rt, rec)
		return
	}

	asm := newAssembler()
	out := readResponsesStream(r.Context(), rsp, asm, func([]byte) error { return nil })
	rec := newCaptureRecord(rt, sf, chain, sentBody, sessionID, requestID, start, rsp.StatusCode)
	rec.FinishReason = out.finish
	rec.Usage = out.usage
	rec.ResponseJSON = out.reassembled
	rec.Truncated = out.truncated
	rec.Error = out.streamErr
	rec.ChunkCount = out.chunks
	if out.truncated || out.streamErr != nil {
		s.captureFor(rt, rec)
		message := "upstream stream ended before completion"
		if out.streamErr != nil {
			message = out.streamErr.Message
		}
		s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", message)
		return
	}

	clientBody := out.reassembled
	if chain.HasResponse() {
		respDomain := &plugins.Response{Body: clientBody}
		if err := chain.FilterResponse(r.Context(), respDomain); err != nil {
			s.logger.Error("response_plugin_failed", map[string]any{"session_id": sessionID, "error": err.Error()})
		} else {
			rec.ResponseFilteredJSON = respDomain.Body
			clientBody = respDomain.Body
		}
	}
	if sf.shapeClient != nil {
		clientBody = sf.shapeClient(clientBody)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rsp.StatusCode)
	_, _ = w.Write(clientBody)
	s.captureFor(rt, rec)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request, cfg *config.Config, rt *route, body []byte, sessionID, requestID string, start time.Time, sf clientSurface) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	chain, err := s.buildChainForRoute(cfg, rt)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "CONFIG_ERROR", err.Error())
		return
	}
	forwardedBody, err := s.filterRequestBody(ctx, chain, body)
	if err != nil {
		s.writePluginFilterError(w, err)
		return
	}

	req, sentBody, err := s.buildUpstream(ctx, cfg, rt, forwardedBody, sessionID, r)
	if err != nil {
		s.writeBuildUpstreamError(w, err)
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		rec := upstreamErrorRecord(rt, sf, requestFilteredBody(chain, sentBody), sentBody, sessionID, requestID, start, err, chain.Applied())
		s.captureFor(rt, rec)
		s.writeError(w, http.StatusBadGateway, "UPSTREAM_ERROR", "upstream request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			respBody = nil
		}
		respBody = translateUpstreamBody(rt.style, resp.StatusCode, respBody)
		rec := newCaptureRecord(rt, sf, chain, sentBody, sessionID, requestID, start, resp.StatusCode)
		rec.Error = providerError(resp.StatusCode, respBody)
		s.passthrough(w, resp, respBody)
		s.captureFor(rt, rec)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "INTERNAL", "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	asm := newAssembler()
	source := func() json.RawMessage { b, _, _ := asm.result(); return b }
	var filter EmitterFilter
	if chain.HasResponse() {
		filter = func(body json.RawMessage) (json.RawMessage, error) {
			resp := &plugins.Response{Body: body}
			if err := chain.FilterResponse(context.Background(), resp); err != nil {
				return nil, err
			}
			return resp.Body, nil
		}
	}
	newEmitter := s.emitterFactory
	if sf.newEmitter != nil {
		newEmitter = sf.newEmitter
	}
	emitter := newEmitter(w, source, filter)

	style := rt.style
	if style == "" {
		style = effectiveStyle(rt.template, rt.model)
	}
	var out streamOutcome
	switch style {
	case config.StyleAnthropic:
		out = readAnthropicStream(ctx, resp, asm, emitter.Write)
	case config.StyleResponses:
		out = readResponsesStream(ctx, resp, asm, emitter.Write)
	default:
		out = readStream(ctx, resp, asm, emitter.Write)
	}
	if sf.newEmitter == nil || !out.truncated {
		_ = emitter.Done()
	}

	rec := newCaptureRecord(rt, sf, chain, sentBody, sessionID, requestID, start, resp.StatusCode)
	rec.FinishReason = out.finish
	rec.Usage = out.usage
	rec.ResponseJSON = out.reassembled
	rec.Truncated = out.truncated
	rec.Error = out.streamErr
	rec.ChunkCount = out.chunks
	if chain.HasResponse() {
		if be, ok := emitter.(*bufferedEmitter); ok {
			rec.ResponseFilteredJSON = be.emittedBody()
		} else if re, ok := emitter.(*responsesEmitter); ok && len(re.emittedBody()) > 0 {
			rec.ResponseFilteredJSON = re.emittedBody()
		} else {
			respDomain := &plugins.Response{Body: out.reassembled}
			if err := chain.FilterResponse(context.Background(), respDomain); err == nil {
				rec.ResponseFilteredJSON = respDomain.Body
			}
		}
	}
	s.captureFor(rt, rec)
}

func (s *Server) captureFor(rt *route, rec *store.CaptureRecord) {
	if rt != nil && rt.inst != nil && rt.inst.Capture != nil && !*rt.inst.Capture {
		return
	}
	s.capture(rec)
}

func (s *Server) capture(rec *store.CaptureRecord) {
	s.estimateCost(rec)
	if err := s.store.Capture(context.Background(), rec); err != nil {
		s.logger.Error("capture_failed", map[string]any{"session_id": rec.SessionID, "error": err.Error()})
		return
	}
	s.logPayloads(rec)
}

func (s *Server) logPayloads(rec *store.CaptureRecord) {
	if !s.cfg.Get().Settings.LogPayloads {
		return
	}
	fields := map[string]any{
		"session_id":  rec.SessionID,
		"alias":       rec.Alias,
		"model":       rec.Model,
		"status_code": rec.StatusCode,
		"duration_ms": rec.DurationMS,
	}
	if len(rec.RequestJSON) > 0 {
		fields["request"] = string(redactPayload(rec.RequestJSON))
	}
	if len(rec.ResponseJSON) > 0 {
		fields["response"] = string(redactPayload(rec.ResponseJSON))
	}
	s.logger.Info("request_payloads", fields)
}

func sessionIDFromRequest(r *http.Request) string {
	for _, h := range []string{"X-Session-Id", "x-opencode-session", "session-id"} {
		if sid := r.Header.Get(h); sid != "" {
			return sid
		}
	}
	return ""
}

func requestFilteredBody(chain *plugins.Chain, sentBody []byte) []byte {
	if !chain.HasRequest() {
		return nil
	}
	return sentBody
}

func parseCompletionMeta(body []byte) (string, json.RawMessage) {
	var c struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return "", nil
	}
	finish := ""
	if len(c.Choices) > 0 {
		finish = c.Choices[0].FinishReason
	}
	return finish, c.Usage
}

func providerError(status int, body []byte) *store.ErrorInfo {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	msg, code := "", ""
	if err := json.Unmarshal(body, &e); err == nil {
		msg = e.Error.Message
		code = stringOf(e.Error.Code)
		if code == "" {
			code = e.Error.Type
		}
	}
	if msg == "" {
		msg = snippet(string(body), 512)
	}
	if code == "" {
		code = "UPSTREAM_ERROR"
	}
	return &store.ErrorInfo{Code: code, Message: msg}
}

func upstreamErrorRecord(rt *route, sf clientSurface, filteredBody, upstreamBody []byte, sessionID, requestID string, start time.Time, cause error, applied []string) *store.CaptureRecord {
	ep := sf.endpoint
	if ep == "" {
		ep = endpoint
	}
	rec := &store.CaptureRecord{
		ID:                  requestID,
		SessionID:           sessionID,
		CreatedAt:           start,
		Alias:               rt.alias,
		Provider:            rt.provider,
		ProviderBaseURL:     rt.template.BaseURL,
		Model:               rt.model,
		Endpoint:            ep,
		DurationMS:          durationMS(start),
		StatusCode:          502,
		RequestJSON:         sf.requestJSON,
		UpstreamRequestJSON: upstreamBody,
		Truncated:           true,
		Error:               &store.ErrorInfo{Code: "UPSTREAM_ERROR", Message: "upstream error: " + cause.Error()},
	}
	if len(filteredBody) > 0 {
		rec.RequestFilteredJSON = filteredBody
	}
	if len(applied) > 0 {
		rec.PluginsApplied = applied
	}
	return rec
}

func ssePayload(line string) []byte {
	const prefix = "data:"
	if !strings.HasPrefix(line, prefix) {
		return nil
	}
	payload := strings.TrimSpace(line[len(prefix):])
	if payload == "" {
		return nil
	}
	return []byte(payload)
}
