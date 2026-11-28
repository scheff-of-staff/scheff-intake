package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/intake"
	"github.com/scheff-of-staff/scheff-intake/internal/message"
	"github.com/scheff-of-staff/scheff-intake/internal/route"
	"github.com/scheff-of-staff/scheff-intake/internal/state"
)

const tok = "intake-token-0123456789abcdef"

type slowTransport struct{ release chan struct{} }

func (s *slowTransport) Name() string { return "gmail" }
func (s *slowTransport) List(ctx context.Context, _ string) ([]string, error) {
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return nil, nil
}
func (s *slowTransport) Get(context.Context, string) (*message.Message, error) { return nil, nil }

type nopHandler struct{}

func (nopHandler) Deliver(context.Context, *message.Message) error { return nil }

func newServer(t *testing.T) (http.Handler, *intake.Runner, *slowTransport) {
	t.Helper()
	routes, _ := route.Parse("Scheff/Capture=capture")
	st, _ := state.Open(filepath.Join(t.TempDir(), "s.json"))
	tr := &slowTransport{release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-tr.release:
		default:
			close(tr.release)
		}
	})
	p := &intake.Poller{Routes: routes, Transport: tr, State: st, Handlers: map[string]intake.Handler{"capture": nopHandler{}}}
	r := intake.NewRunner(p, time.Minute)
	h, err := New(Config{Token: tok, Runner: r})
	if err != nil {
		t.Fatal(err)
	}
	return h, r, tr
}

func call(h http.Handler, method, path, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAuth(t *testing.T) {
	h, _, _ := newServer(t)
	for _, b := range []string{"", "wrong-wrong-wrong-wrong", strings.ToUpper(tok)} {
		if rec := call(h, "POST", "/api/v1/poll", b); rec.Code != http.StatusUnauthorized {
			t.Errorf("bearer %q: %d", b, rec.Code)
		}
	}
	if rec := call(h, "GET", "/healthz", ""); rec.Code != 200 {
		t.Fatalf("healthz %d", rec.Code)
	}
}

func TestPollAndStatus(t *testing.T) {
	h, r, tr := newServer(t)
	rec := call(h, "POST", "/api/v1/poll", tok)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"started"`) {
		t.Fatalf("poll %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(h, "POST", "/api/v1/poll", tok); rec.Code != http.StatusConflict {
		t.Fatalf("second poll %d", rec.Code)
	}
	var st map[string]any
	_ = json.Unmarshal(call(h, "GET", "/api/v1/status", tok).Body.Bytes(), &st)
	if st["running"] != true {
		t.Fatalf("status %v", st)
	}
	close(tr.release)
	for r.Status().Running {
		time.Sleep(10 * time.Millisecond)
	}
	_ = json.Unmarshal(call(h, "GET", "/api/v1/status", tok).Body.Bytes(), &st)
	if st["running"] != false || st["last"] == nil || st["seen"] == nil {
		t.Fatalf("status after %v", st)
	}
}

func TestAdoptParameter(t *testing.T) {
	h, r, tr := newServer(t)
	if rec := call(h, "POST", "/api/v1/poll?adopt=1", tok); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"adopting"`) {
		t.Fatalf("adopt %d %s", rec.Code, rec.Body.String())
	}
	close(tr.release)
	for r.Status().Running {
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Join(r.Status().LastAdopt, ","); got != strings.Join(r.Handlers(), ",") {
		t.Fatalf("adopt=1 adopted %q, want every route", got)
	}
	for _, bad := range []string{"yes", "0", "capture,nope", ",", "capture,capture"} {
		if rec := call(h, "POST", "/api/v1/poll?adopt="+bad, tok); rec.Code != http.StatusBadRequest {
			t.Errorf("adopt=%s: %d", bad, rec.Code)
		}
	}
}

func TestAdoptSomeHandlers(t *testing.T) {
	h, r, tr := newServer(t)
	first := r.Handlers()[0]
	rec := call(h, "POST", "/api/v1/poll?adopt="+first, tok)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"adopting"`) {
		t.Fatalf("adopt %d %s", rec.Code, rec.Body.String())
	}
	close(tr.release)
	for r.Status().Running {
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Join(r.Status().LastAdopt, ","); got != first {
		t.Fatalf("adopted %q", got)
	}
}

func TestTokenRequired(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("no token accepted")
	}
	if _, err := New(Config{Token: "short"}); err == nil {
		t.Fatal("short token accepted")
	}
}

func TestUnknownPath404(t *testing.T) {
	h, _, _ := newServer(t)
	if rec := call(h, "GET", "/", tok); rec.Code != http.StatusNotFound {
		t.Fatalf("/ = %d", rec.Code)
	}
}
