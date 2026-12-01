package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
	"github.com/amirzamli/shimmer-llmgateway/internal/store"
)

// validateDecisionRequest validates the portable decision envelope. Keep state,
// criteria and extension fields as raw JSON so forwarding never rounds numbers
// or discards provider-specific fields. Providers validate model-specific limits.
func validateDecisionRequest(body []byte) (string, error) {
	var req struct {
		Model     string                     `json:"model"`
		State     json.RawMessage            `json:"state"`
		Questions map[string]json.RawMessage `json:"questions"`
		Stream    bool                       `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", fmt.Errorf("invalid request body: %w", err)
	}
	if strings.TrimSpace(req.Model) == "" {
		return "", fmt.Errorf("model is required")
	}
	if len(req.State) == 0 || string(req.State) == "null" {
		return "", fmt.Errorf("state is required and cannot be null")
	}
	if req.State[0] != '"' && req.State[0] != '{' && req.State[0] != '[' {
		return "", fmt.Errorf("state must be a string, object, or array")
	}
	if req.Stream {
		return "", fmt.Errorf("decisions do not support streaming")
	}
	if len(req.Questions) == 0 {
		return "", fmt.Errorf("questions must be a non-empty object")
	}
	for name, raw := range req.Questions {
		var q struct {
			Type         string          `json:"type"`
			Instructions string          `json:"instructions"`
			Criteria     json.RawMessage `json:"criteria"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || strings.TrimSpace(name) == "" || strings.TrimSpace(q.Instructions) == "" {
			return "", fmt.Errorf("question %q requires a type and instructions", name)
		}
		switch q.Type {
		case "noul":
		case "choice":
			var criteria map[string]json.RawMessage
			if json.Unmarshal(q.Criteria, &criteria) != nil || len(criteria) < 2 {
				return "", fmt.Errorf("choice question %q requires at least two named criteria", name)
			}
		case "score":
			var criteria []json.RawMessage
			if json.Unmarshal(q.Criteria, &criteria) != nil || len(criteria) < 2 {
				return "", fmt.Errorf("score question %q requires at least two ordered criteria", name)
			}
		default:
			return "", fmt.Errorf("question %q: supported types are noul, choice, score", name)
		}
	}
	return req.Model, nil
}

func (s *Server) handleDecisions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	cfg := s.cfg.Get()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "read body: "+err.Error())
		return
	}
	requestedModel, err := validateDecisionRequest(body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", err.Error())
		return
	}
	inst, model, err := cfg.Resolve(requestedModel)
	if err != nil {
		s.writeResolveError(w, err)
		return
	}
	tmpl := cfg.Templates[inst.Template]
	style := effectiveStyle(tmpl, model)
	if !config.IsDecisionStyle(style) {
		if tmpl.DecisionPath == "" || tmpl.OAuth {
			s.writeError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "provider does not support decisions")
			return
		}
		style = config.StyleDecisions
	}
	rt := &route{inst: inst, template: tmpl, style: style, model: model,
		alias: inst.Alias, provider: tmpl.Name, decision: true}
	sessionID := store.NormalizeSessionID(sessionIDFromRequest(r))
	w.Header().Set("X-Gateway-Session-Id", sessionID)
	s.handleNonStream(w, r, cfg, rt, body, sessionID, store.NewID(), start, clientSurface{
		endpoint: "/v1/decisions", requestJSON: body, shapeClient: identityBody,
	})
}

// modelEndpoints adds capability metadata without changing OpenAI model ids.
func modelEndpoints(tmpl *config.Template, model string) []string {
	if config.IsDecisionStyle(effectiveStyle(tmpl, model)) {
		return []string{"/v1/decisions"}
	}
	endpoints := []string{"/v1/chat/completions", "/v1/responses"}
	if tmpl.DecisionPath != "" {
		endpoints = append(endpoints, "/v1/decisions")
	}
	return endpoints
}
