// Package gateway implements the HTTP proxy, SSE streaming, provider protocol
// translation, request/response capture, and embedded UI serving.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/api"
	"github.com/amirzamli/shimmer-llmgateway/internal/config"
	"github.com/amirzamli/shimmer-llmgateway/internal/logging"
	"github.com/amirzamli/shimmer-llmgateway/internal/oauth"
	"github.com/amirzamli/shimmer-llmgateway/internal/pricing"
	"github.com/amirzamli/shimmer-llmgateway/internal/secrets"
	"github.com/amirzamli/shimmer-llmgateway/internal/store"
	"github.com/amirzamli/shimmer-llmgateway/web"
)

const (
	endpoint   = "/v1/chat/completions"
	uiDiskPath = "web/index.html"
)

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

var providerTransport = &http.Transport{
	DialContext: (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
	IdleConnTimeout:       90 * time.Second,
}

var nonStreamProviderTransport = func() *http.Transport {
	t := providerTransport.Clone()
	t.ResponseHeaderTimeout = 10 * time.Minute
	return t
}()

var errOAuthEndpoint = errors.New("oauth template must use the fixed ChatGPT Codex endpoint")

// Server is the capture-only LLM gateway.
type Server struct {
	cfg             *config.ConfigManager
	store           *store.Store
	logger          *logging.Logger
	client          *http.Client
	nonStreamClient *http.Client
	secrets         *secrets.Store
	oauth           *OAuthResolver
	api             *api.API

	emitterFactory func(w http.ResponseWriter, source EmitterSource, filter EmitterFilter) Emitter

	pricing          *pricing.Table
	pricingMu        sync.RWMutex
	pricingRefreshMu sync.Mutex
	pricingSourceURL string
	pricingPath      string
	pricingCancel    context.CancelFunc
	pricingDone      chan struct{}

	listenAddrs []string

	modelsMu     sync.Mutex
	remoteModels map[string]remoteModelEntry
}

func New(cfg *config.ConfigManager, st *store.Store, logger *logging.Logger, configPath string, masterKey []byte, listenAddrs []string) (*Server, error) {
	sec, err := secrets.Open(st.Path()+".secrets.json", masterKey)
	if err != nil {
		return nil, fmt.Errorf("gateway: open secrets %s.secrets.json: %w", st.Path(), err)
	}
	pt, perr := pricing.Load(pricing.DefaultPath)
	if perr != nil {
		logger.Error("pricing_load_failed", map[string]any{"error": perr.Error()})
	}
	client := &http.Client{Transport: providerTransport, CheckRedirect: noRedirect}
	nonStreamClient := &http.Client{Transport: nonStreamProviderTransport, CheckRedirect: noRedirect}
	life := oauth.NewLifecycle()
	oauthResolver := NewOAuthResolver(sec, client, oauth.Config{}, life)
	apiHandler := api.New(cfg, configPath, st, sec, logger, client, oauthResolver)
	apiHandler.SetOAuthLifecycle(life)
	apiHandler.SetOAuthListenAddrs(listenAddrs)
	apiHandler.SetModelCatalog(pt)

	s := &Server{
		cfg:              cfg,
		store:            st,
		logger:           logger,
		client:           client,
		nonStreamClient:  nonStreamClient,
		secrets:          sec,
		oauth:            oauthResolver,
		api:              apiHandler,
		emitterFactory:   newStreamEmitter,
		pricing:          pt,
		pricingSourceURL: pricing.SourceURL,
		pricingPath:      pricing.DefaultPath,
		listenAddrs:      listenAddrs,
		pricingDone:      make(chan struct{}),
		remoteModels:     make(map[string]remoteModelEntry),
	}
	apiHandler.SetPricingRefresher(s.RefreshPricing)
	fallback := embeddedOpenCodeGoCatalogEntry()
	if len(fallback.models) > 0 {
		fallback.fetchedAt = time.Now()
		for _, inst := range cfg.Get().Instances {
			if inst.Template == "opencode_go" {
				s.remoteModels[inst.Alias] = fallback
			}
		}
	}
	s.startPricingRefresh()
	return s, nil
}

func (s *Server) Close() error {
	if s.pricingCancel != nil {
		s.pricingCancel()
		<-s.pricingDone
	}
	return nil
}

// RefreshPricing downloads the latest pricing snapshot, writes it to disk,
// swaps the live in-memory table, updates the API model catalog, and backfills
// any previously unpriced requests.
func (s *Server) RefreshPricing(ctx context.Context) (api.PricingRefreshResult, error) {
	s.pricingRefreshMu.Lock()
	defer s.pricingRefreshMu.Unlock()

	src := s.pricingSourceURL
	if src == "" {
		src = pricing.SourceURL
	}
	outPath := s.pricingPath
	if outPath == "" {
		outPath = pricing.DefaultPath
	}
	ft, err := pricing.FetchAndBuildContext(ctx, src, 30*time.Second)
	if err != nil {
		s.logger.Warn("pricing_refresh_failed", map[string]any{"error": err.Error()})
		return api.PricingRefreshResult{}, err
	}
	if err := pricing.WriteSnapshot(outPath, ft); err != nil {
		s.logger.Warn("pricing_snapshot_write_failed", map[string]any{"error": err.Error()})
		return api.PricingRefreshResult{}, err
	}
	pt, err := pricing.Load(outPath)
	if err != nil {
		return api.PricingRefreshResult{}, err
	}
	s.pricingMu.Lock()
	s.pricing = pt
	s.pricingMu.Unlock()
	s.api.SetModelCatalog(pt)
	BackfillCostsWithTable(ctx, s.store, s.logger, pt)

	models := 0
	for _, p := range ft.Providers {
		models += len(p.Models)
	}
	return api.PricingRefreshResult{
		Providers: len(ft.Providers),
		Models:    models,
		FetchedAt: ft.FetchedAt,
		Schema:    pt.Schema(),
	}, nil
}

func (s *Server) hasPricing() bool {
	s.pricingMu.RLock()
	ok := s.pricing != nil
	s.pricingMu.RUnlock()
	return ok
}

func (s *Server) startPricingRefresh() {
	ctx, cancel := context.WithCancel(context.Background())
	s.pricingCancel = cancel
	wakeup := make(chan struct{}, 1)
	s.cfg.OnReload(func(*config.Config) {
		select {
		case wakeup <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(s.pricingDone)
		triedMissing := false
		for {
			h := s.cfg.Get().Settings.PricingRefreshHours
			if h <= 0 {
				select {
				case <-ctx.Done():
					return
				case <-wakeup:
					continue
				}
			}
			if !triedMissing && !s.hasPricing() {
				triedMissing = true
				_, _ = s.RefreshPricing(ctx)
				continue
			}
			triedMissing = true
			t := time.NewTimer(time.Duration(h) * time.Hour)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-wakeup:
				t.Stop()
			case <-t.C:
				_, _ = s.RefreshPricing(ctx)
			}
		}
	}()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("POST /v1/chat/completions", s.handleChatCompletions)
	mux.HandleFunc("POST /v1/decisions", s.handleDecisions)
	mux.HandleFunc("POST /v1/responses", s.handleResponses)
	mux.HandleFunc("GET /v1/responses/{id}", s.handleResponsesGet)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.Handle("/api/", s.guard(s.api.Handler()))
	mux.Handle("GET /{$}", s.guard(http.HandlerFunc(s.handleUI)))
	return s.accessLog(mux)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		fields := map[string]any{
			"method":      r.Method,
			"path":        r.URL.Path,
			"status":      rec.status,
			"bytes":       rec.bytes,
			"duration_ms": durationMS(start),
			"remote_addr": r.RemoteAddr,
		}
		if sid := rec.Header().Get("X-Gateway-Session-Id"); sid != "" {
			fields["session_id"] = sid
		} else if sid := r.Header.Get("X-Session-Id"); sid != "" {
			fields["session_id"] = sid
		}
		s.logger.Info("request", fields)
	})
}

var (
	indexHTMLOnce sync.Once
	indexHTML     []byte
)

// handleUI serves web/index.html from disk when present (for live editing),
// falling back to the build-time embedded copy.
func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	if data, err := os.ReadFile(uiDiskPath); err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
		return
	}
	indexHTMLOnce.Do(func() {
		if data, err := web.FS.ReadFile("index.html"); err == nil {
			indexHTML = data
		}
	})
	if indexHTML == nil {
		http.Error(w, "embedded UI missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(indexHTML)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) passthrough(w http.ResponseWriter, resp *http.Response, body []byte) {
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	w.Write(body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"code": code, "message": message})
	s.logger.Warn("request_rejected", map[string]any{"status": status, "code": code, "message": message})
}

func durationMS(start time.Time) int64 {
	return time.Since(start).Milliseconds()
}

func snippet(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}
