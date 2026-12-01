package gateway

import (
	"net/http"
	"sort"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
)

type modelObject struct {
	ID        string   `json:"id"`
	Object    string   `json:"object"`
	Created   int64    `json:"created"`
	OwnedBy   string   `json:"owned_by"`
	Endpoints []string `json:"endpoints,omitempty"`
}

// handleModels returns an OpenAI-shaped model list across all enabled instances:
// unprefixed model IDs (deduped, first instance wins), alias/model IDs, and
// configured model_aliases.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Get()
	data := []modelObject{}
	seenUnprefixed := map[string]bool{}
	seenAliased := map[string]bool{}
	for _, inst := range cfg.Instances {
		if inst.Disabled {
			continue
		}
		models := inst.EffectiveModels(cfg)
		tmpl := cfg.Templates[inst.Template]
		decisionIDs := map[string]bool{}
		if tmpl.DecisionPath != "" || config.IsDecisionStyle(tmpl.Style) {
			discovered, decisions := s.api.DiscoverModels(cfg, inst, r.URL.Query().Get("refresh") == "1")
			if len(inst.Models) == 0 && len(discovered) > 0 {
				models = discovered
			}
			for _, id := range decisions {
				decisionIDs[id] = true
			}
		}
		endpoints := func(model string) []string {
			if decisionIDs[model] {
				return []string{"/v1/decisions"}
			}
			return modelEndpoints(tmpl, model)
		}
		if inst.Template == "opencode_go" {
			if discovered := s.liveProviderModels(r.Context(), cfg, inst); len(discovered) > 0 {
				models = discovered
			}
		}
		for _, m := range models {
			if !seenUnprefixed[m] {
				seenUnprefixed[m] = true
				data = append(data, modelObject{ID: m, Object: "model", OwnedBy: inst.Template, Endpoints: endpoints(m)})
			}
			id := inst.Alias + "/" + m
			if !seenAliased[id] {
				seenAliased[id] = true
				data = append(data, modelObject{ID: id, Object: "model", OwnedBy: inst.Template, Endpoints: endpoints(m)})
			}
		}
		for _, key := range sortedMapKeys(inst.ModelAliases) {
			if !seenUnprefixed[key] {
				seenUnprefixed[key] = true
				data = append(data, modelObject{ID: key, Object: "model", OwnedBy: inst.Template, Endpoints: endpoints(inst.ModelAliases[key])})
			}
			id := inst.Alias + "/" + key
			if !seenAliased[id] {
				seenAliased[id] = true
				data = append(data, modelObject{ID: id, Object: "model", OwnedBy: inst.Template, Endpoints: endpoints(inst.ModelAliases[key])})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) isDiscoveredDecisionModel(cfg *config.Config, inst *config.Instance, model string) bool {
	tmpl := cfg.Templates[inst.Template]
	if tmpl.DecisionPath == "" {
		return false
	}
	_, decisions := s.api.DiscoverModels(cfg, inst, false)
	for _, id := range decisions {
		if id == model {
			return true
		}
	}
	return false
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
