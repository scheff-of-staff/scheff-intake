package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/scheff-of-staff/scheff-intake/internal/intake"
	"github.com/scheff-of-staff/scheff-intake/internal/message"
)

const testToken = "sink-token-0123456789abcdef"

// sink records what a handler posted.
type sink struct {
	mu     sync.Mutex
	bodies []map[string]any
	header http.Header
	status int
	srv    *httptest.Server
}

func newSink(t *testing.T) *sink {
	s := &sink{status: 200}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("handler sent invalid JSON: %v", err)
		}
		s.mu.Lock()
		s.bodies = append(s.bodies, body)
		s.header = r.Header.Clone()
		status := s.status
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"ok":true,"echo":"untrusted text the sink saw"}`)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

type fixture struct {
	Decoded struct {
		ID        string           `json:"id"`
		Headers   []message.Header `json:"headers"`
		Snippet   string           `json:"snippet"`
		TextPlain string           `json:"text_plain"`
		TextHTML  string           `json:"text_html"`
	} `json:"decoded"`
}

func loadMessages(t *testing.T) map[string]*message.Message {
	t.Helper()
	raw, err := os.ReadFile("testdata/parity/messages.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx []fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	out := map[string]*message.Message{}
	for _, f := range fx {
		d := f.Decoded
		out[d.ID] = &message.Message{ID: d.ID, Headers: d.Headers, Snippet: d.Snippet, TextPlain: d.TextPlain, TextHTML: d.TextHTML}
	}
	return out
}

func loadGolden(t *testing.T, name string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/parity/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCaptureParity(t *testing.T) {
	msgs := loadMessages(t)
	for _, g := range loadGolden(t, "capture.json") {
		id := g["id"].(string)
		s := newSink(t)
		h := &Capture{URL: s.srv.URL, Token: testToken}
		err := h.Deliver(context.Background(), msgs[id])
		if g["text"] == "" {
			// The webhook refuses an empty text (and n8n answers 500), so
			// intake rejects it instead of retrying it every poll.
			if !intake.IsRejected(err) || len(s.bodies) != 0 {
				t.Errorf("%s: empty capture: err %v, posted %d", id, err, len(s.bodies))
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		want := map[string]any{"text": g["text"], "source": "capture-email", "source_email_id": id}
		if !reflect.DeepEqual(s.bodies[0], want) {
			t.Errorf("%s:\n got %q\nwant %q", id, s.bodies[0], want)
		}
		if s.header.Get("X-Scheff-Token") != testToken || !strings.HasPrefix(s.header.Get("Content-Type"), "application/json") {
			t.Errorf("%s: headers %v", id, s.header)
		}
	}
}

func TestResearchParity(t *testing.T) {
	msgs := loadMessages(t)
	for _, g := range loadGolden(t, "research.json") {
		id := g["id"].(string)
		s := newSink(t)
		h := &Research{URL: s.srv.URL, Token: testToken}
		if err := h.Deliver(context.Background(), msgs[id]); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		// The parsed fields match the workflow; the provenance fields let
		// research-create record the request as research_intake did (P5b).
		want := map[string]any{"title": g["title"], "request": g["request"], "level": g["level"],
			"budget_usd": g["budget_usd"], "seeds": g["seeds"], "validate": g["validate"],
			"source": "email", "source_email_id": id}
		if from := msgs[id].Header("From"); from != "" {
			want["source_email_from"] = from
		}
		if !reflect.DeepEqual(s.bodies[0], want) {
			t.Errorf("%s:\n got %v\nwant %v", id, s.bodies[0], want)
		}
		if s.header.Get("X-Scheff-Token") != testToken {
			t.Errorf("%s: token header missing", id)
		}
	}
}

func TestNewsletterSendsTheMessage(t *testing.T) {
	s := newSink(t)
	h := &Newsletter{URL: s.srv.URL, Token: testToken}
	m := &message.Message{ID: "18c0ffee", Headers: []message.Header{{Name: "From", Value: "Weekly <issue@news.example>"}, {Name: "subject", Value: "Fwd: Issue 12"}},
		TextPlain: "plain", TextHTML: "<p>html</p>", Snippet: "not sent"}
	if err := h.Deliver(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": "18c0ffee", "from": "Weekly <issue@news.example>", "subject": "Fwd: Issue 12", "text_plain": "plain", "text_html": "<p>html</p>"}
	if !reflect.DeepEqual(s.bodies[0], want) {
		t.Fatalf("got %v", s.bodies[0])
	}
	if s.header.Get("Authorization") != "Bearer "+testToken {
		t.Fatalf("auth header %q", s.header.Get("Authorization"))
	}
}

func TestStatusMapping(t *testing.T) {
	m := &message.Message{ID: "x1", Headers: []message.Header{{Name: "Subject", Value: "s"}}, Snippet: "hi", TextPlain: "body"}
	for _, c := range []struct {
		status       int
		ok, rejected bool
	}{
		{200, true, false}, {202, true, false},
		{400, false, true}, {401, false, true}, {404, false, true}, {413, false, true},
		{408, false, false}, {429, false, false}, {500, false, false}, {502, false, false}, {503, false, false},
	} {
		for name, h := range map[string]func(url string) intake.Handler{
			"capture":    func(u string) intake.Handler { return &Capture{URL: u, Token: testToken} },
			"research":   func(u string) intake.Handler { return &Research{URL: u, Token: testToken} },
			"newsletter": func(u string) intake.Handler { return &Newsletter{URL: u, Token: testToken} },
		} {
			s := newSink(t)
			s.status = c.status
			err := h(s.srv.URL).Deliver(context.Background(), m)
			if (err == nil) != c.ok || intake.IsRejected(err) != c.rejected {
				t.Errorf("%s HTTP %d: err %v", name, c.status, err)
			}
			if err != nil && strings.Contains(err.Error(), "untrusted") {
				t.Errorf("%s HTTP %d: response body leaked into the error: %v", name, c.status, err)
			}
		}
	}
}

func TestNetworkErrorIsRetried(t *testing.T) {
	s := newSink(t)
	url := s.srv.URL
	s.srv.Close()
	err := (&Capture{URL: url, Token: testToken}).Deliver(context.Background(), &message.Message{ID: "x", Snippet: "hi"})
	if err == nil || intake.IsRejected(err) {
		t.Fatalf("err %v", err)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, c := range []interface{ Validate() error }{
		&Capture{URL: "", Token: testToken},
		&Capture{URL: "ftp://x", Token: testToken},
		&Research{URL: "http://n8n:5678/webhook/research-create", Token: ""},
		&Newsletter{URL: "http://reader:8446/api/v1/newsletter", Token: "short"},
	} {
		if c.Validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	if err := (&Newsletter{URL: "http://scheff-reader:8446/api/v1/newsletter", Token: testToken}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestSourceMailboxSentOnlyForNamedSources(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	c := &Capture{URL: srv.URL, Token: "t"}
	m := &message.Message{ID: "side:1", Source: "side", TextPlain: "note", Headers: []message.Header{{Name: "Subject", Value: "s"}}}
	if err := c.Deliver(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if got["source_mailbox"] != "side" {
		t.Fatalf("capture payload = %v", got)
	}
	m.Source = ""
	_ = c.Deliver(context.Background(), m)
	if _, ok := got["source_mailbox"]; ok {
		t.Fatal("default source sends source_mailbox")
	}
}
