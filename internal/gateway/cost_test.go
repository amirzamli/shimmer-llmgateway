package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/pricing"
	"github.com/amirzamli/shimmer-llmgateway/internal/store"
)

func TestUsageTokensOpenAI(t *testing.T) {
	u := json.RawMessage(`{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,
		"prompt_tokens_details":{"cached_tokens":40}}`)
	p, c, cached := usageTokens(u)
	if p != 100 || c != 20 || cached != 40 {
		t.Errorf("tokens = %d/%d cached %d, want 100/20/40", p, c, cached)
	}
}

func TestUsageTokensDeepSeek(t *testing.T) {
	u := json.RawMessage(`{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,
		"prompt_cache_hit_tokens":70,"prompt_cache_miss_tokens":30}`)
	p, c, cached := usageTokens(u)
	if p != 100 || c != 5 || cached != 70 {
		t.Errorf("tokens = %d/%d cached %d, want 100/5/70", p, c, cached)
	}
}

func TestUsageTokensEmptyAndGarbage(t *testing.T) {
	if p, c, cached := usageTokens(nil); p != 0 || c != 0 || cached != 0 {
		t.Errorf("nil usage = %d/%d/%d, want 0/0/0", p, c, cached)
	}
	if p, c, cached := usageTokens(json.RawMessage(`not json`)); p != 0 || c != 0 || cached != 0 {
		t.Errorf("garbage usage = %d/%d/%d, want 0/0/0", p, c, cached)
	}
}

// pricingFixture is a controlled generated-table snapshot covering the shapes
// the cost tests need: an openai list price, a lab price plus its commandcode
// inherited re-listing, and a local (unpriced) ollama model.
const pricingFixture = `{
  "schema": 1,
  "source": "https://models.dev/api.json",
  "fetched_at": "2026-08-31T12:00:00Z",
  "providers": [
    {"id": "openai", "name": "OpenAI", "base_url": "https://api.openai.com/v1", "models": [
      {"id": "gpt-4o-mini", "input": 0.15, "output": 0.6, "cache_read": 0.075}
    ]},
    {"id": "deepseek", "name": "DeepSeek", "base_url": "https://api.deepseek.com", "models": [
      {"id": "deepseek-v4-flash", "input": 0.14, "output": 0.28, "cache_read": 0.0028}
    ]},
    {"id": "ollama", "name": "ollama", "base_url": "http://localhost:11434/v1", "models": [
      {"id": "llama3.1", "local": true}
    ]},
    {"id": "commandcode", "name": "commandcode", "base_url": "https://api.commandcode.ai/provider/v1",
     "inherited": true, "models": [
      {"id": "deepseek/deepseek-v4-flash", "input": 0.14, "output": 0.28, "cache_read": 0.0028, "inherited_from": "deepseek"}
    ]}
  ]
}`

// loadPricingFixture writes the fixture to disk and loads it through
// pricing.Load (the runtime entry point) — the package no longer embeds a
// table, so tests supply their own file.
func loadPricingFixture(t *testing.T) *pricing.Table {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(pricingFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	tab, err := pricing.Load(path)
	if err != nil {
		t.Fatalf("pricing.Load: %v", err)
	}
	return tab
}

func TestEstimateCostPricedModel(t *testing.T) {
	tab := loadPricingFixture(t)
	s := &Server{pricing: tab}
	rec := &store.CaptureRecord{
		Model: "gpt-4o-mini",
		Usage: json.RawMessage(`{"prompt_tokens":1000000,"completion_tokens":1000000,
			"prompt_tokens_details":{"cached_tokens":500000}}`),
	}
	s.estimateCost(rec)
	if !rec.CostPriced {
		t.Error("gpt-4o-mini should be priced")
	}
	// 500k fresh input at $0.15 + 500k cache read at $0.075 + 1M output at $0.6.
	if rec.CostInput != 0.075 || rec.CostCacheRead != 0.0375 || rec.CostOutput != 0.6 {
		t.Errorf("split = in %v cache %v out %v, want 0.075/0.0375/0.6",
			rec.CostInput, rec.CostCacheRead, rec.CostOutput)
	}
	if rec.PromptTokens != 1000000 || rec.CompletionTokens != 1000000 || rec.CachedTokens != 500000 {
		t.Errorf("tokens = %d/%d/%d, want 1M/1M/500k", rec.PromptTokens, rec.CompletionTokens, rec.CachedTokens)
	}
	if rec.CostTotal != rec.CostInput+rec.CostCacheRead+rec.CostOutput {
		t.Errorf("total %v != sum of split", rec.CostTotal)
	}
}

func TestEstimateCostUnknownAndLocalModels(t *testing.T) {
	tab := loadPricingFixture(t)
	s := &Server{pricing: tab}
	for _, model := range []string{"some-custom-model", "llama3.1"} {
		rec := &store.CaptureRecord{
			Model: model,
			Usage: json.RawMessage(`{"prompt_tokens":100,"completion_tokens":50}`),
		}
		s.estimateCost(rec)
		if rec.CostPriced {
			t.Errorf("%s should be unpriced", model)
		}
		if rec.CostTotal != 0 {
			t.Errorf("%s cost = %v, want 0", model, rec.CostTotal)
		}
		if rec.PromptTokens != 100 {
			t.Errorf("%s: token counts should still be recorded, got %d", model, rec.PromptTokens)
		}
	}
}

func TestEstimateCostNoPricingTable(t *testing.T) {
	s := &Server{} // pricing nil — estimation is skipped entirely
	rec := &store.CaptureRecord{
		Model: "gpt-4o-mini",
		Usage: json.RawMessage(`{"prompt_tokens":100,"completion_tokens":50}`),
	}
	s.estimateCost(rec)
	if rec.CostPriced || rec.CostTotal != 0 || rec.PromptTokens != 0 {
		t.Errorf("nil pricing table must leave the record untouched, got %+v", rec)
	}
}

func TestEstimateCostProviderAware(t *testing.T) {
	tab := loadPricingFixture(t)
	s := &Server{pricing: tab}

	// A commandcode-routed deepseek request prices with the commandcode entry
	// (inherited from DeepSeek's catalog prices), not the openai defaults.
	rec := &store.CaptureRecord{
		Provider:        "commandcode",
		ProviderBaseURL: "https://api.commandcode.ai/provider/v1",
		Model:           "deepseek/deepseek-v4-flash",
		Usage: json.RawMessage(`{"prompt_tokens":1000000,"completion_tokens":1000000,
			"prompt_tokens_details":{"cached_tokens":500000}}`),
	}
	s.estimateCost(rec)
	if !rec.CostPriced {
		t.Fatal("commandcode deepseek-v4-flash should be priced via inheritance")
	}
	// 500k fresh at $0.14 + 500k cache read at $0.0028 + 1M output at $0.28.
	if rec.CostInput != 0.07 || rec.CostCacheRead != 0.0014 || rec.CostOutput != 0.28 {
		t.Errorf("split = in %v cache %v out %v, want 0.07/0.0014/0.28",
			rec.CostInput, rec.CostCacheRead, rec.CostOutput)
	}
	if rec.CostSchema == "" || len(rec.CostSchema) <= len("models.dev@") {
		t.Errorf("CostSchema = %q, want the models.dev@<date> stamp", rec.CostSchema)
	}
}

func TestPricingRefreshAPI(t *testing.T) {
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"openai": {
				"id": "openai",
				"name": "OpenAI",
				"models": {
					"gpt-4o": {
						"id": "gpt-4o",
						"name": "GPT-4o",
						"cost": {"input": 2.5, "output": 10.0, "cache_read": 1.25}
					}
				}
			}
		}`))
	}))
	defer catalog.Close()

	provider := newFakeProvider(t, nil)
	var logs bytes.Buffer
	srv, st := newGatewayServer(t, provider, twoInstanceTOML, defaultEnv, &logs)
	srv.pricingRefreshMu.Lock()
	srv.pricingSourceURL = catalog.URL
	srv.pricingPath = filepath.Join(t.TempDir(), "models.json")
	srv.pricingRefreshMu.Unlock()

	// Seed an unpriced capture so refresh verifies both live table swap and backfill.
	if err := st.Capture(context.Background(), &store.CaptureRecord{
		ID:        "req_unpriced_1",
		SessionID: "sess_refresh_1",
		CreatedAt: time.Now().UTC(),
		Alias:     "one",
		Provider:  "openai",
		Model:     "gpt-4o",
		Endpoint:  "/v1/chat/completions",
		Usage:     json.RawMessage(`{"prompt_tokens":1000000,"completion_tokens":1000000}`),
	}); err != nil {
		t.Fatalf("seed unpriced capture: %v", err)
	}

	gs := httptest.NewServer(srv.Handler())
	defer gs.Close()

	req, err := http.NewRequest(http.MethodPost, gs.URL+"/api/pricing/refresh", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/pricing/refresh status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		Providers int    `json:"providers"`
		Models    int    `json:"models"`
		FetchedAt string `json:"fetched_at"`
		Schema    string `json:"schema"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Providers < 1 || out.Models < 1 || out.FetchedAt == "" || out.Schema == "" {
		t.Errorf("unexpected refresh response: %+v", out)
	}
	if _, err := os.Stat(srv.pricingPath); err != nil {
		t.Errorf("pricing snapshot not written: %v", err)
	}

	// Verify previously unpriced capture was backfilled.
	gotReq, err := st.GetRequest(context.Background(), "sess_refresh_1", 1)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if !gotReq.CostPriced || gotReq.CostTotal != 12.5 {
		t.Errorf("backfilled cost = total %v priced %v, want 12.5 true", gotReq.CostTotal, gotReq.CostPriced)
	}

	// Verify live estimateCost uses the newly swapped pricing table.
	rec := &store.CaptureRecord{
		Provider: "openai",
		Model:    "gpt-4o",
		Usage:    json.RawMessage(`{"prompt_tokens":1000000,"completion_tokens":0}`),
	}
	srv.estimateCost(rec)
	if !rec.CostPriced || rec.CostTotal != 2.5 {
		t.Errorf("live estimateCost after refresh = total %v priced %v, want 2.5 true", rec.CostTotal, rec.CostPriced)
	}

	// Verify upstream failure returns 502.
	badCatalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer badCatalog.Close()
	srv.pricingRefreshMu.Lock()
	srv.pricingSourceURL = badCatalog.URL
	srv.pricingRefreshMu.Unlock()
	errResp, err := http.Post(gs.URL+"/api/pricing/refresh", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	errResp.Body.Close()
	if errResp.StatusCode != http.StatusBadGateway {
		t.Errorf("failed refresh status = %d, want 502", errResp.StatusCode)
	}
}

func TestPricingRefreshDynamicEnableViaSettings(t *testing.T) {
	fetched := make(chan struct{}, 1)
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"openai": {
				"id": "openai",
				"name": "OpenAI",
				"models": {
					"gpt-4o": {"id": "gpt-4o", "name": "GPT-4o", "cost": {"input": 2.5, "output": 10.0}}
				}
			}
		}`))
		select {
		case fetched <- struct{}{}:
		default:
		}
	}))
	defer catalog.Close()

	provider := newFakeProvider(t, nil)
	srv, _ := newGatewayServer(t, provider, twoInstanceTOML, defaultEnv, bytes.NewBuffer(nil))
	srv.pricingMu.Lock()
	srv.pricing = nil
	srv.pricingMu.Unlock()
	srv.pricingRefreshMu.Lock()
	srv.pricingSourceURL = catalog.URL
	srv.pricingPath = filepath.Join(t.TempDir(), "models.json")
	srv.pricingRefreshMu.Unlock()

	gs := httptest.NewServer(srv.Handler())
	defer gs.Close()

	req, err := http.NewRequest(http.MethodPatch, gs.URL+"/api/settings", strings.NewReader(`{"pricing_refresh_hours":1}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/settings status = %d, want 200", resp.StatusCode)
	}

	select {
	case <-fetched:
	case <-time.After(2 * time.Second):
		t.Fatal("background pricing refresh did not trigger after enabling pricing_refresh_hours")
	}
}
