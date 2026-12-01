package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
)

// Model-fetch tuning: the provider /models list is cached in-memory for
// modelsCacheTTL (no persistence, no timers beyond the TTL), the client has a
// bounded timeout, and the response body is capped so an abusive provider
// cannot exhaust memory.
const (
	modelsCacheTTL      = 5 * time.Minute
	modelsFetchTimeout  = 10 * time.Second
	modelsResponseLimit = 16 << 20 // 16 MiB: large catalogs include descriptions/pricing
	// modelsGenericError is the only error surfaced to the UI on a failed
	// fetch; the /api/ surface is unauthenticated, so base_url/network detail
	// goes to the gateway log only.
	modelsGenericError   = "provider models unavailable"
	modelsSourceProvider = "provider"
	modelsSourceCatalog  = "catalog"
	modelsSourceConfig   = "config"
)

// modelsClient fetches provider /models endpoints with a bounded timeout and
// redirect-following disabled: a redirecting or malicious provider base_url
// must not bounce the /models fetch to an internal endpoint.
var modelsClient = &http.Client{
	Timeout: modelsFetchTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// instanceModels is the GET /api/instances/{alias}/models response. Source is
// "provider" for a live fetch and "config" for configured-model fallback.
// Error is the generic string above, present only on an actual fetch failure.
type instanceModels struct {
	Alias          string    `json:"alias"`
	Models         []string  `json:"models"`
	DecisionModels []string  `json:"decision_models,omitempty"`
	Source         string    `json:"source"`
	FetchedAt      time.Time `json:"fetched_at"`
	Error          string    `json:"error,omitempty"`
}

// modelsCacheEntry is a cached fetch result keyed by instance alias. The
// generic error is cached too, so a failing provider is not re-hammered on
// every request within the TTL.
type modelsCacheEntry struct {
	models    []string
	decisions []string
	fetchedAt time.Time
	err       string
}

// modelsFlightCall is one in-flight /models fetch for an alias. Concurrent
// callers that arrive while it runs wait on done and reuse its entry instead of
// duplicating the upstream call. The entry is set before done is closed.
type modelsFlightCall struct {
	done  chan struct{}
	entry modelsCacheEntry
}

// handleInstanceModels serves the provider model list for an instance, from the
// TTL cache when fresh unless ?refresh=1 bypasses it. Disabled instances are
// served too (the UI needs the list to re-enable them); an unknown alias is a
// 404 NOT_FOUND.
func (a *API) handleInstanceModels(w http.ResponseWriter, r *http.Request) {
	alias := r.PathValue("alias")
	cfg := a.mgr.Get()
	inst, ok := cfg.Instance(alias)
	if !ok {
		a.writeError(w, http.StatusNotFound, "NOT_FOUND", fmt.Sprintf("instance %q not found", alias))
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	writeJSON(w, http.StatusOK, a.fetchInstanceModels(cfg, inst, refresh))
}

// fetchInstanceModels returns the model list for an instance, serving the TTL
// cache when fresh (unless refresh) and otherwise fetching <base_url>/models.
// Anthropic-style templates have no OpenAI /models endpoint, so they always
// fall back to the configured models (source "config"). OAuth templates (the
// ChatGPT codex endpoint) likewise do not expose the OpenAI /models contract;
// they use the configured models with source "config". Any fetch failure falls
// back to the configured models with source "config" and the generic error
// string; the underlying detail is logged, never surfaced.
func (a *API) fetchInstanceModels(cfg *config.Config, inst *config.Instance, refresh bool) instanceModels {
	if tmpl, ok := cfg.Templates[inst.Template]; ok && tmpl.OAuth {
		if models := a.chatGPTCatalogModels(cfg, inst); len(models) > 0 {
			return instanceModels{Alias: inst.Alias, Models: models, Source: modelsSourceCatalog, FetchedAt: time.Now()}
		}
		return instanceModels{Alias: inst.Alias, Models: inst.EffectiveModels(cfg), Source: modelsSourceConfig, FetchedAt: time.Now()}
	}
	if tmpl, ok := cfg.Templates[inst.Template]; ok && tmpl.Style == config.StyleAnthropic {
		return instanceModels{Alias: inst.Alias, Models: inst.EffectiveModels(cfg), Source: modelsSourceConfig, FetchedAt: time.Now()}
	}
	if !refresh {
		a.modelsMu.Lock()
		if e, ok := a.modelsCache[inst.Alias]; ok && time.Since(e.fetchedAt) < modelsCacheTTL {
			a.modelsMu.Unlock()
			return instanceModels{Alias: inst.Alias, Models: e.models, DecisionModels: e.decisions, Source: modelsSourceOf(e.err), FetchedAt: e.fetchedAt, Error: e.err}
		}
		a.modelsMu.Unlock()
	}

	entry := a.flightModelsFetch(cfg, inst)

	a.modelsMu.Lock()
	a.modelsCache[inst.Alias] = entry
	a.modelsMu.Unlock()

	return instanceModels{Alias: inst.Alias, Models: entry.models, DecisionModels: entry.decisions, Source: modelsSourceOf(entry.err), FetchedAt: entry.fetchedAt, Error: entry.err}
}

// flightModelsFetch is a small singleflight for provider /models fetches:
// the first caller for an alias runs the fetch, later callers wait on the
// shared done channel and reuse its result, so concurrent misses never
// duplicate the upstream call. golang.org/x/sync/singleflight is deliberately
// not imported — a mutex + in-flight map is ~20 lines and avoids a new
// dependency for this one call site.
func (a *API) flightModelsFetch(cfg *config.Config, inst *config.Instance) modelsCacheEntry {
	a.modelsMu.Lock()
	if c, ok := a.modelsFlight[inst.Alias]; ok {
		a.modelsMu.Unlock()
		<-c.done
		return c.entry
	}
	c := &modelsFlightCall{done: make(chan struct{})}
	a.modelsFlight[inst.Alias] = c
	a.modelsMu.Unlock()

	models, decisions, fetchedAt, err := a.fetchProviderModels(cfg, inst)
	entry := modelsCacheEntry{models: models, decisions: decisions, fetchedAt: fetchedAt, err: err}
	if err != "" {
		entry.models = inst.EffectiveModels(cfg)
		if tmpl := cfg.Templates[inst.Template]; tmpl != nil && config.IsDecisionStyle(tmpl.Style) {
			entry.decisions = entry.models
		}
	}
	c.entry = entry
	close(c.done)

	a.modelsMu.Lock()
	delete(a.modelsFlight, inst.Alias)
	a.modelsMu.Unlock()
	return entry
}

// invalidateModels drops the cached fetch result for an alias (called after a
// successful PATCH or DELETE so a recycled or reconfigured alias never serves a
// stale provider list).
func (a *API) invalidateModels(alias string) {
	a.modelsMu.Lock()
	delete(a.modelsCache, alias)
	a.modelsMu.Unlock()
}

// DiscoverModels shares the dashboard catalog cache with the gateway model list.
// Decision-only providers classify their configured fallback models as decisions too.
func (a *API) DiscoverModels(cfg *config.Config, inst *config.Instance, refresh bool) ([]string, []string) {
	result := a.fetchInstanceModels(cfg, inst, refresh)
	if tmpl := cfg.Templates[inst.Template]; tmpl != nil && config.IsDecisionStyle(tmpl.Style) {
		return result.Models, result.Models
	}
	return result.Models, result.DecisionModels
}

type providerModel struct {
	ID           string `json:"id"`
	Architecture struct {
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
}

// fetchProviderModels merges OpenRouter's chat and decision catalogs. Native
// TypeSafe catalogs use models[].name rather than OpenAI's data[].id.
func (a *API) fetchProviderModels(cfg *config.Config, inst *config.Instance) ([]string, []string, time.Time, string) {
	tmpl, ok := cfg.Templates[inst.Template]
	if !ok {
		return nil, nil, time.Now(), modelsGenericError
	}
	modelURL := strings.TrimRight(tmpl.BaseURL, "/") + "/models"
	catalog, err := a.fetchModelCatalog(cfg, inst, modelURL)
	if err != nil {
		a.logger.Warn("models_fetch_failed", map[string]any{"alias": inst.Alias, "error": err.Error()})
		return nil, nil, time.Now(), modelsGenericError
	}
	ids, decisions := []string{}, []string{}
	seen, decisionSeen := map[string]bool{}, map[string]bool{}
	add := func(models []providerModel, decision bool) {
		for _, model := range models {
			id := strings.TrimSpace(model.ID)
			if id == "" {
				continue
			}
			if !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
			isDecision := decision || config.IsDecisionStyle(tmpl.Style)
			for _, modality := range model.Architecture.OutputModalities {
				if modality == "decisions" {
					isDecision = true
				}
			}
			if isDecision && !decisionSeen[id] {
				decisions = append(decisions, id)
				decisionSeen[id] = true
			}
		}
	}
	add(catalog, false)
	if inst.Template == "openrouter" || strings.HasPrefix(tmpl.BaseURL, "https://openrouter.ai/") {
		extra, err := a.fetchModelCatalog(cfg, inst, modelURL+"?output_modalities=decisions")
		if err != nil {
			// Preserve the ordinary catalog if the optional endpoint is unavailable.
			a.logger.Warn("decision_models_fetch_failed", map[string]any{"alias": inst.Alias, "error": err.Error()})
		} else {
			add(extra, true)
		}
	}
	return ids, decisions, time.Now(), ""
}

func (a *API) fetchModelCatalog(cfg *config.Config, inst *config.Instance, modelURL string) ([]providerModel, error) {
	req, err := http.NewRequest(http.MethodGet, modelURL, nil)
	if err != nil {
		return nil, err
	}
	if key := a.fetchKey(cfg, inst); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("User-Agent", config.UserAgent)
	resp, err := modelsClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsResponseLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > modelsResponseLimit {
		return nil, fmt.Errorf("models catalog exceeds size limit")
	}
	var payload struct {
		Data   []providerModel `json:"data"`
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload.Data != nil {
		return payload.Data, nil
	}
	if payload.Models != nil {
		models := make([]providerModel, 0, len(payload.Models))
		for _, m := range payload.Models {
			models = append(models, providerModel{ID: m.Name})
		}
		return models, nil
	}
	return nil, fmt.Errorf("unrecognized models catalog")
}

// fetchKey returns the provider key for an instance with §6.2 precedence: the
// api_key_env environment variable first, then the UI-managed secrets file. An
// empty result means the provider is keyless and the fetch proceeds without an
// Authorization header.
func (a *API) fetchKey(cfg *config.Config, inst *config.Instance) string {
	key, _ := a.sec.ResolveKey(inst.EffectiveAPIKeyEnv(cfg), inst.Alias)
	return key
}

func (a *API) chatGPTCatalogModels(cfg *config.Config, inst *config.Instance) []string {
	a.modelsMu.Lock()
	catalog := a.catalog
	a.modelsMu.Unlock()
	if catalog == nil {
		return nil
	}
	if len(inst.Models) > 0 {
		return append([]string(nil), inst.Models...)
	}
	ids := catalog.ModelIDs("openai")
	models := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "gpt-5.5-pro" || id == "gpt-5.6" {
			continue
		}
		majorText, minorText := catalogVersionParts(id)
		major, minor, ok := parseGPTCatalogVersion(majorText, minorText)
		if ok && (major > 5 || (major == 5 && minor > 4)) {
			models = append(models, id)
		}
	}
	seen := make(map[string]bool, len(models))
	for _, id := range models {
		seen[id] = true
	}
	for _, id := range inst.EffectiveModels(cfg) {
		if id == "" || seen[id] || id == "gpt-5.5-pro" || id == "gpt-5.6" {
			continue
		}
		majorText, minorText := catalogVersionParts(id)
		major, minor, ok := parseGPTCatalogVersion(majorText, minorText)
		if ok && (major > 5 || (major == 5 && minor > 4)) {
			models = append(models, id)
			seen[id] = true
		}
	}
	return models
}

// catalogVersionParts splits supported gpt-N and gpt-N.M identifiers, including
// optional lowercase variant suffixes such as gpt-6-luna and gpt-5.6-sol.
func catalogVersionParts(id string) (string, string) {
	if !strings.HasPrefix(id, "gpt-") {
		return "", ""
	}
	rest := strings.TrimPrefix(id, "gpt-")
	major, minor := rest, "0"
	if dot := strings.IndexByte(rest, '.'); dot >= 0 {
		major, minor = rest[:dot], rest[dot+1:]
	}
	return major, minor
}

func parseGPTCatalogVersion(majorText, minorText string) (int, int, bool) {
	i := 0
	for i < len(majorText) && majorText[i] >= '0' && majorText[i] <= '9' {
		i++
	}
	if i == 0 || (i < len(majorText) && !validModelSuffix(majorText[i:])) {
		return 0, 0, false
	}
	major, err := strconv.Atoi(majorText[:i])
	if err != nil {
		return 0, 0, false
	}
	minor := 0
	if minorText != "0" {
		// A minor may have a lowercase variant suffix (e.g. 6-sol),
		// but never an arbitrary/non-numeric prefix or uppercase suffix.
		i := 0
		for i < len(minorText) && minorText[i] >= '0' && minorText[i] <= '9' {
			i++
		}
		if i == 0 {
			return 0, 0, false
		}
		minor, err = strconv.Atoi(minorText[:i])
		if err != nil {
			return 0, 0, false
		}
		if i < len(minorText) && !validModelSuffix(minorText[i:]) {
			return 0, 0, false
		}
	}
	return major, minor, true
}

func validModelSuffix(s string) bool {
	if len(s) == 0 || s[0] != '-' || len(s) == 1 {
		return false
	}
	for _, r := range s[1:] {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' {
			return false
		}
	}
	return true
}

func modelsSourceOf(err string) string {
	if err == "" {
		return modelsSourceProvider
	}
	return modelsSourceConfig
}
