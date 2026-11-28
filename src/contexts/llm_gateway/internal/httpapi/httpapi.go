// Package httpapi is the HTTP layer: routes, the middleware chain of decision
// D6 and the chat handler.
//
// Two handlers exist on purpose (security S-6): the API handler serves tenants;
// the ops handler serves /metrics, /healthz and /readyz and is bound to a
// different listener that is never exposed to tenants.
package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"llm-inference-gateway/src/contexts/llm_gateway/config"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/obs"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// Deps are everything the HTTP layer needs. All fields are required.
type Deps struct {
	Cfg       *config.Config
	Router    ports.Router
	Admission ports.Admission
	Limiter   ports.Limiter
	Store     ports.StartRecordStore
	Counter   ports.TokenCounter
	IDs       ports.IDGen
	Clock     ports.Clock
	Metrics   *obs.Metrics
	Logger    *slog.Logger
}

type tenantKey struct {
	id   string
	hash [sha256.Size]byte
}

// Server builds the handlers.
type Server struct {
	d       Deps
	tenants []tenantKey
}

// New creates the HTTP layer. Tenant key hashes are decoded once here.
func New(d Deps) (*Server, error) {
	s := &Server{d: d}
	for _, t := range d.Cfg.Tenants {
		raw, err := hex.DecodeString(t.KeySHA256)
		if err != nil || len(raw) != sha256.Size {
			return nil, fmt.Errorf("tenant %q: key_sha256 is not a sha256 hex string", t.ID)
		}
		tk := tenantKey{id: t.ID}
		copy(tk.hash[:], raw)
		s.tenants = append(s.tenants, tk)
	}
	return s, nil
}

// APIHandler serves the public API. Middleware order follows D6:
// request id, recover, body limit, auth, then the handler (parse, validate,
// model lookup, admission, routing).
func (s *Server) APIHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	mux.HandleFunc("GET /v1/models", s.models)
	// Everything else, including /metrics, is a plain 404 on this listener.
	var h http.Handler = mux
	h = s.auth(h)
	h = s.bodyLimit(h)
	h = s.recoverer(h)
	return s.requestID(h)
}

// OpsHandler serves /healthz, /readyz and /metrics. ready reports whether the
// gateway can take traffic.
func (s *Server) OpsHandler(ready func() bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	if s.d.Cfg.Metrics.Enabled {
		mux.Handle("GET /metrics", s.d.Metrics.Handler())
	}
	return mux
}

// models answers GET /v1/models with the models that have a healthy backend.
func (s *Server) models(w http.ResponseWriter, _ *http.Request) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	out := struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list", Data: []model{}}
	for _, name := range s.d.Router.Models() {
		out.Data = append(out.Data, model{ID: name, Object: "model", OwnedBy: "llm-inference-gateway"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
