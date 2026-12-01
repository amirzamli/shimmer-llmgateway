package gateway

import (
	"context"
	_ "embed"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/config"
)

type remoteModelEntry struct {
	models    []string
	styles    map[string]string
	fetchedAt time.Time
}

const (
	remoteModelsTTL   = 24 * time.Hour
	openCodeGoDocsURL = "https://opencode.ai/docs/go/"
)

var openCodeGoEndpointRow = regexp.MustCompile(`(?is)<tr>\s*<td>.*?</td>\s*<td>\s*([^<]+?)\s*</td>\s*<td>\s*<code[^>]*>\s*([^<]+?)\s*</code>`)

//go:embed opencode_go_catalog.json
var embeddedOpenCodeGoCatalog []byte

func (s *Server) liveProviderModels(ctx context.Context, cfg *config.Config, inst *config.Instance) []string {
	entry, ok := s.liveProviderCatalog(ctx, cfg, inst)
	if !ok {
		return nil
	}
	return entry.models
}

// liveProviderCatalog scrapes the documented OpenCode Go endpoint table so
// newly added models and their protocols (chat / responses / anthropic) are
// discovered without waiting for a gateway release.
func (s *Server) liveProviderCatalog(ctx context.Context, cfg *config.Config, inst *config.Instance) (remoteModelEntry, bool) {
	s.modelsMu.Lock()
	cached, hasCached := s.remoteModels[inst.Alias]
	if hasCached && time.Since(cached.fetchedAt) < remoteModelsTTL {
		s.modelsMu.Unlock()
		return cached, true
	}
	s.modelsMu.Unlock()

	tmpl, ok := cfg.Templates[inst.Template]
	if !ok || inst.Template != "opencode_go" {
		if hasCached {
			return cached, true
		}
		return remoteModelEntry{}, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openCodeGoDocsURL, nil)
	if err != nil {
		return remoteModelEntry{}, false
	}
	req.Header.Set("User-Agent", config.UserAgent)
	client := &http.Client{Transport: providerTransport, Timeout: 10 * time.Second, CheckRedirect: noRedirect}
	resp, err := client.Do(req)
	if err != nil {
		s.logger.Warn("opencode_go_catalog_fetch_failed", map[string]any{"url": openCodeGoDocsURL, "error": err.Error()})
		return cached, hasCached
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.logger.Warn("opencode_go_catalog_fetch_failed", map[string]any{"url": openCodeGoDocsURL, "status": resp.StatusCode})
		return cached, hasCached
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return cached, hasCached
	}
	entry := parseOpenCodeGoCatalog(body, tmpl.BaseURL)
	if len(entry.models) == 0 {
		return cached, hasCached
	}
	entry.fetchedAt = time.Now()
	s.modelsMu.Lock()
	s.remoteModels[inst.Alias] = entry
	s.modelsMu.Unlock()
	return entry, true
}

func parseOpenCodeGoCatalog(body []byte, baseURL string) remoteModelEntry {
	base := strings.TrimRight(baseURL, "/")
	entry := remoteModelEntry{styles: make(map[string]string)}
	seen := make(map[string]bool)
	for _, match := range openCodeGoEndpointRow.FindAllSubmatch(body, -1) {
		model := strings.TrimSpace(html.UnescapeString(string(match[1])))
		endpoint := strings.TrimSpace(html.UnescapeString(string(match[2])))
		if model == "" || seen[model] || !strings.HasPrefix(endpoint, base) {
			continue
		}
		var style string
		switch {
		case strings.HasSuffix(endpoint, "/responses"):
			style = config.StyleResponses
		case strings.HasSuffix(endpoint, "/messages"):
			style = config.StyleAnthropic
		case strings.HasSuffix(endpoint, "/chat/completions"):
			style = config.StyleOpenAI
		default:
			continue
		}
		seen[model] = true
		entry.models = append(entry.models, model)
		entry.styles[model] = style
	}
	return entry
}

func embeddedOpenCodeGoCatalogEntry() remoteModelEntry {
	var snapshot struct {
		Models []struct {
			ID    string `json:"id"`
			Style string `json:"style"`
		} `json:"models"`
	}
	if err := json.Unmarshal(embeddedOpenCodeGoCatalog, &snapshot); err != nil {
		return remoteModelEntry{}
	}
	entry := remoteModelEntry{styles: make(map[string]string)}
	for _, model := range snapshot.Models {
		if model.ID == "" || model.Style == "" || entry.styles[model.ID] != "" {
			continue
		}
		entry.models = append(entry.models, model.ID)
		entry.styles[model.ID] = model.Style
	}
	return entry
}
