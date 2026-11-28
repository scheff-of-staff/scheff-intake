// Package web is intake's HTTP surface: an orchestrator's schedule
// starts a poll, and anyone holding the token can read the status.
// There is no UI. Every route but /healthz needs
// Authorization: Bearer <INTAKE_API_TOKEN>.
//
//	POST /api/v1/poll           202 {"status":"started"} | 409 {"status":"running"}
//	POST /api/v1/poll?adopt=1   record what's in the window without delivering (takeover)
//	GET  /api/v1/status         running, last poll's counts, records kept
//	GET  /healthz
package web

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/intake"
)

// Config wires the server.
type Config struct {
	Token  string // 16+ characters
	Runner *intake.Runner
}

// New builds the handler.
func New(cfg Config) (http.Handler, error) {
	if len(cfg.Token) < 16 {
		return nil, errors.New("web: an API token of at least 16 characters is required")
	}
	if cfg.Runner == nil {
		return nil, errors.New("web: a runner is required")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("POST /api/v1/poll", func(w http.ResponseWriter, r *http.Request) {
		adopt, err := parseAdopt(r.URL.Query().Get("adopt"), cfg.Runner.Handlers())
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if !cfg.Runner.Start(adopt) {
			writeJSON(w, http.StatusConflict, map[string]string{"status": "running"})
			return
		}
		log.Printf("poll: started adopt=%v", adopt)
		status := "started"
		if len(adopt) > 0 {
			status = "adopting"
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": status})
	})
	mux.HandleFunc("GET /api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		st := cfg.Runner.Status()
		out := map[string]any{"running": st.Running, "adopting": st.Adopting, "seen": st.Seen}
		if !st.LastFinished.IsZero() {
			out["last_finished"] = st.LastFinished.UTC().Format(time.RFC3339)
			out["last"] = st.Last
			out["last_adopt"] = st.LastAdopt
			if st.LastErr != "" {
				out["last_error"] = st.LastErr
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	token := []byte(cfg.Token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != "/healthz" {
			h := r.Header.Get("Authorization")
			if !strings.HasPrefix(h, "Bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(h, "Bearer ")), token) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "API token required"})
				return
			}
		}
		mux.ServeHTTP(w, r)
	}), nil
}

// parseAdopt reads ?adopt=: absent (deliver everything), 1 (adopt every
// route), or a comma-separated list of the routes' handlers.
func parseAdopt(v string, handlers []string) ([]string, error) {
	switch v {
	case "":
		return nil, nil
	case "1":
		return handlers, nil
	}
	known := map[string]bool{}
	for _, h := range handlers {
		known[h] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, h := range strings.Split(v, ",") {
		if !known[h] || seen[h] {
			return nil, fmt.Errorf("adopt must be 1 or a list of route handlers (%s)", strings.Join(handlers, ", "))
		}
		seen[h] = true
		out = append(out, h)
	}
	return out, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
