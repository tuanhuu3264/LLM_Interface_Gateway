package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/apierror"
	"llm-inference-gateway/src/contexts/llm_gateway/internal/obs"
)

// reqInfo is filled in as a request moves through the middleware chain, so the
// outermost middleware can log and measure it at the end.
type reqInfo struct {
	id     string
	tenant string
	route  string
	stream bool
}

type ctxKey struct{}

func info(ctx context.Context) *reqInfo {
	if v, ok := ctx.Value(ctxKey{}).(*reqInfo); ok {
		return v
	}
	return &reqInfo{}
}

// statusWriter records the status code. Unwrap lets http.ResponseController
// reach the real connection for Flush and deadlines.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		start := time.Now()

		ri := &reqInfo{
			id:    s.d.IDs.NewID(),
			route: routeOf(r),
		}

		w.Header().Set("x-request-id", ri.id)
		obs.TagRequestID(r.Context(), ri.id)

		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), ctxKey{}, ri)))

		code := sw.status
		if code == 0 {
			code = http.StatusOK
		}
		elapsed := time.Since(start)
		s.d.Metrics.RequestDuration.WithLabelValues(ri.route, strconv.Itoa(code), strconv.FormatBool(ri.stream)).Observe(elapsed.Seconds())
		// The access log never contains headers, bodies, prompts or keys.
		s.d.Logger.LogAttrs(r.Context(), slog.LevelInfo, "request",
			slog.String("request_id", ri.id), slog.String("tenant_id", ri.tenant),
			slog.String("method", r.Method), slog.String("route", ri.route),
			slog.Int("status", code), slog.Bool("stream", ri.stream),
			slog.Float64("duration_ms", float64(elapsed.Microseconds())/1000))
	})
}

// need to refactor if we have more than one route and more than one request type, but for now this is enough to get the
func routeOf(r *http.Request) string {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		return "chat"
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		return "models"
	default:
		return "other"
	}
}

// all requests go to the same handler, which parses the body and dispatches to the right backend. The middleware chain is:
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			s.d.Logger.Error("panic in handler", "request_id", info(r.Context()).id, "panic", fmt.Sprint(rec))
			apierror.Write(w, apierror.New(apierror.Internal, "internal error"))
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) bodyLimit(next http.Handler) http.Handler {
	max := s.d.Cfg.Server.MaxBodyBytes
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut {

			if r.ContentLength > max {
				apierror.Write(w, apierror.New(apierror.RequestTooLarge, "request body is too large"))
				return
			}

			r.Body = http.MaxBytesReader(w, r.Body, max)
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.d.Cfg.Server.ReadBodyTimeout))
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := bearer(r.Header.Get("Authorization"))
		if !ok {
			apierror.Write(w, apierror.New(apierror.InvalidAPIKey, "missing or malformed Authorization header; use 'Authorization: Bearer <key>'"))
			return
		}
		sum := sha256.Sum256([]byte(key))
		tenant := ""
		for _, t := range s.tenants {
			if subtle.ConstantTimeCompare(sum[:], t.hash[:]) == 1 {
				tenant = t.id
			}
		}
		if tenant == "" {
			apierror.Write(w, apierror.New(apierror.InvalidAPIKey, "invalid API key"))
			return
		}
		info(r.Context()).tenant = tenant
		next.ServeHTTP(w, r)
	})
}

func bearer(h string) (string, bool) {
	const p = "Bearer "
	if len(h) <= len(p) || !strings.EqualFold(h[:len(p)], p) {
		return "", false
	}
	return strings.TrimSpace(h[len(p):]), true
}

// isBodyTooLarge reports whether err came from MaxBytesReader.
func isBodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}
