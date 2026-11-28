package gmail

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
)

const (
	readonly   = "https://www.googleapis.com/auth/gmail.readonly"
	testSecret = "client-secret-xyz"
	testRT     = "refresh-token-abc"
)

// fakeGoogle serves the token endpoint and the Gmail API.
type fakeGoogle struct {
	t        *testing.T
	mu       sync.Mutex
	refresh  int
	scope    string
	tokenErr string // e.g. invalid_grant
	expires  int
	pages    map[string]string          // pageToken → JSON
	messages map[string]json.RawMessage // id → message JSON
	fail401  int                        // answer 401 this many times
	queries  []string
	srv      *httptest.Server
}

func newFake(t *testing.T) *fakeGoogle {
	f := &fakeGoogle{t: t, scope: readonly, expires: 3600, pages: map[string]string{}, messages: map[string]json.RawMessage{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("client_id") != "cid" ||
			r.PostForm.Get("client_secret") != testSecret || r.PostForm.Get("refresh_token") != testRT {
			t.Errorf("token request form %v", r.PostForm)
		}
		if f.tokenErr != "" {
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"error":%q,"error_description":"Token has been expired or revoked."}`, f.tokenErr)
			return
		}
		f.refresh++
		fmt.Fprintf(w, `{"access_token":"at-%d","expires_in":%d,"scope":%q,"token_type":"Bearer"}`, f.refresh, f.expires, f.scope)
	})
	mux.HandleFunc("GET /gmail/v1/users/me/messages", func(w http.ResponseWriter, r *http.Request) {
		if !f.authorized(w, r) {
			return
		}
		f.mu.Lock()
		f.queries = append(f.queries, r.URL.Query().Get("q")+"|"+r.URL.Query().Get("pageToken"))
		page := f.pages[r.URL.Query().Get("pageToken")]
		f.mu.Unlock()
		if page == "" {
			page = `{"resultSizeEstimate":0}`
		}
		_, _ = io.WriteString(w, page)
	})
	mux.HandleFunc("GET /gmail/v1/users/me/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !f.authorized(w, r) {
			return
		}
		if r.URL.Query().Get("format") != "full" {
			t.Errorf("format %q", r.URL.Query().Get("format"))
		}
		m, ok := f.messages[r.PathValue("id")]
		if !ok {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND"}}`)
			return
		}
		_, _ = w.Write(m)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGoogle) authorized(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail401 > 0 {
		f.fail401--
		w.WriteHeader(401)
		return false
	}
	if want := fmt.Sprintf("Bearer at-%d", f.refresh); r.Header.Get("Authorization") != want {
		f.t.Errorf("Authorization %q, want %q", r.Header.Get("Authorization"), want)
	}
	return true
}

func (f *fakeGoogle) client() *Client {
	return &Client{ClientID: "cid", ClientSecret: testSecret, RefreshToken: testRT,
		TokenURL: f.srv.URL + "/token", APIBase: f.srv.URL + "/gmail/v1/users/me"}
}

func TestGetDecodesLikeTheWorkflows(t *testing.T) {
	raw, err := os.ReadFile("../handler/testdata/parity/messages.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx []struct {
		Gmail   json.RawMessage `json:"gmail"`
		Decoded struct {
			ID        string           `json:"id"`
			Headers   []message.Header `json:"headers"`
			Snippet   string           `json:"snippet"`
			TextPlain string           `json:"text_plain"`
			TextHTML  string           `json:"text_html"`
		} `json:"decoded"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	f := newFake(t)
	for _, x := range fx {
		f.messages[x.Decoded.ID] = x.Gmail
	}
	c := f.client()
	for _, x := range fx {
		d := x.Decoded
		m, err := c.Get(context.Background(), d.ID)
		if err != nil {
			t.Fatalf("%s: %v", d.ID, err)
		}
		if m.ID != d.ID || m.ThreadID != "t-"+d.ID || !reflect.DeepEqual(m.Headers, d.Headers) || m.Snippet != d.Snippet ||
			m.TextPlain != d.TextPlain || m.TextHTML != d.TextHTML || !reflect.DeepEqual(m.Labels, []string{"Label_1"}) {
			t.Errorf("%s: decoded %+v\nwant %+v", d.ID, m, d)
		}
	}
	if f.refresh != 1 {
		t.Errorf("refreshed %d times, want 1 (the access token is cached)", f.refresh)
	}
}

func TestGetInternalDate(t *testing.T) {
	f := newFake(t)
	f.messages["abc123"] = json.RawMessage(`{"id":"abc123","internalDate":"1795000000000","payload":{"mimeType":"text/plain","headers":[]}}`)
	m, err := f.client().Get(context.Background(), "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Internal.Equal(time.UnixMilli(1795000000000)) {
		t.Fatalf("internal %v", m.Internal)
	}
}

func TestListPages(t *testing.T) {
	f := newFake(t)
	f.pages[""] = `{"messages":[{"id":"a1","threadId":"t"},{"id":"a2","threadId":"t"}],"nextPageToken":"p2"}`
	f.pages["p2"] = `{"messages":[{"id":"a3","threadId":"t"}]}`
	ids, err := f.client().List(context.Background(), `label:"Scheff/Capture" newer_than:7d`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "a1,a2,a3" {
		t.Fatalf("ids %v", ids)
	}
	if strings.Join(f.queries, ";") != `label:"Scheff/Capture" newer_than:7d|;label:"Scheff/Capture" newer_than:7d|p2` {
		t.Fatalf("queries %v", f.queries)
	}
}

func TestListEmpty(t *testing.T) {
	f := newFake(t)
	ids, err := f.client().List(context.Background(), "label:x")
	if err != nil || len(ids) != 0 {
		t.Fatalf("%v %v", ids, err)
	}
}

func TestTokenRenewedAfterExpiry(t *testing.T) {
	f := newFake(t)
	f.expires = 120
	c := f.client()
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		if _, err := c.List(context.Background(), "label:x"); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(61 * time.Second) // within a minute of expiry
	if _, err := c.List(context.Background(), "label:x"); err != nil {
		t.Fatal(err)
	}
	if f.refresh != 2 {
		t.Fatalf("refreshes %d, want 2", f.refresh)
	}
}

func TestUnauthorizedRefreshesOnce(t *testing.T) {
	f := newFake(t)
	f.fail401 = 1
	if _, err := f.client().List(context.Background(), "label:x"); err != nil {
		t.Fatal(err)
	}
	f.fail401 = 5
	_, err := f.client().List(context.Background(), "label:x")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err %v", err)
	}
}

func TestRevokedTokenSaysRunAuth(t *testing.T) {
	f := newFake(t)
	f.tokenErr = "invalid_grant"
	_, err := f.client().List(context.Background(), "label:x")
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), "scheff-intake auth") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), testRT) || strings.Contains(err.Error(), testSecret) {
		t.Fatal("secret in error")
	}
}

func TestBroaderScopeRefused(t *testing.T) {
	f := newFake(t)
	f.scope = readonly + " https://www.googleapis.com/auth/gmail.modify"
	_, err := f.client().List(context.Background(), "label:x")
	if err == nil || !strings.Contains(err.Error(), "gmail.readonly") {
		t.Fatalf("err %v", err)
	}
}

func TestGetErrors(t *testing.T) {
	f := newFake(t)
	c := f.client()
	if _, err := c.Get(context.Background(), "../../etc"); err == nil {
		t.Fatal("bad id accepted")
	}
	_, err := c.Get(context.Background(), "missing1")
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "NOT_FOUND") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "at-1") {
		t.Fatal("access token in error")
	}
}

func TestValidate(t *testing.T) {
	for _, c := range []*Client{{}, {ClientID: "x", ClientSecret: "y"}, {ClientID: "x", RefreshToken: "z"}} {
		if c.Validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	if (&Client{ClientID: "x", ClientSecret: "y", RefreshToken: "z"}).Validate() != nil {
		t.Error("rejected a complete client")
	}
}
