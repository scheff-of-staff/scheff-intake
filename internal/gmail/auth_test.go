package gmail

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeConsent struct {
	srv       *httptest.Server
	challenge string
	scope     string
	noRT      bool
	gotForm   url.Values
}

func newFakeConsent(t *testing.T) *fakeConsent {
	f := &fakeConsent{scope: readonly}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.gotForm = r.PostForm
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"bad verifier"}`)
			return
		}
		rt := `,"refresh_token":"1//new-refresh"`
		if f.noRT {
			rt = ""
		}
		fmt.Fprintf(w, `{"access_token":"at","expires_in":3599,"scope":%q,"token_type":"Bearer"%s}`, f.scope, rt)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// browser plays the operator: open the consent URL, "approve", and
// follow the redirect back to the loopback listener with the given code
// and state (state "" means: echo the real one).
func (f *fakeConsent) consent(t *testing.T, state string, extra url.Values) *Consent {
	return &Consent{ClientID: "cid", ClientSecret: testSecret, AuthURL: "https://accounts.example/o/oauth2/v2/auth", TokenURL: f.srv.URL,
		Timeout: 5 * time.Second,
		OnURL: func(raw string) {
			u, err := url.Parse(raw)
			if err != nil {
				t.Error(err)
				return
			}
			q := u.Query()
			f.challenge = q.Get("code_challenge")
			for k, want := range map[string]string{"client_id": "cid", "response_type": "code", "scope": readonly,
				"access_type": "offline", "prompt": "consent", "code_challenge_method": "S256"} {
				if q.Get(k) != want {
					t.Errorf("auth URL %s = %q, want %q", k, q.Get(k), want)
				}
			}
			if !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") || q.Get("state") == "" || len(f.challenge) < 43 {
				t.Errorf("auth URL %s", raw)
			}
			cb := url.Values{"code": {"4/code"}, "state": {q.Get("state")}}
			if state != "" {
				cb.Set("state", state)
			}
			for k, v := range extra {
				cb[k] = v
			}
			go func() {
				resp, err := http.Get(q.Get("redirect_uri") + "?" + cb.Encode())
				if err == nil {
					resp.Body.Close()
				}
			}()
		}}
}

func TestConsentFlow(t *testing.T) {
	f := newFakeConsent(t)
	rt, err := f.consent(t, "", nil).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rt != "1//new-refresh" {
		t.Fatalf("refresh token %q", rt)
	}
	if f.gotForm.Get("grant_type") != "authorization_code" || f.gotForm.Get("code") != "4/code" || f.gotForm.Get("client_secret") != testSecret ||
		!strings.HasPrefix(f.gotForm.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Fatalf("exchange form %v", f.gotForm)
	}
}

func TestConsentWrongState(t *testing.T) {
	f := newFakeConsent(t)
	if _, err := f.consent(t, "forged", nil).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("err %v", err)
	}
}

func TestConsentDenied(t *testing.T) {
	f := newFakeConsent(t)
	_, err := f.consent(t, "", url.Values{"error": {"access_denied"}, "code": {""}}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("err %v", err)
	}
}

func TestConsentBroaderScopeRefused(t *testing.T) {
	f := newFakeConsent(t)
	f.scope = readonly + " https://mail.google.com/"
	if _, err := f.consent(t, "", nil).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "gmail.readonly") {
		t.Fatalf("err %v", err)
	}
}

func TestConsentNoRefreshToken(t *testing.T) {
	f := newFakeConsent(t)
	f.noRT = true
	if _, err := f.consent(t, "", nil).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "refresh token") {
		t.Fatalf("err %v", err)
	}
}

func TestConsentTimesOut(t *testing.T) {
	c := &Consent{ClientID: "cid", ClientSecret: testSecret, AuthURL: "https://accounts.example/auth", TokenURL: "http://127.0.0.1:1",
		Timeout: 50 * time.Millisecond, OnURL: func(string) {}}
	if _, err := c.Run(context.Background()); err == nil {
		t.Fatal("no timeout")
	}
}

func TestClientFile(t *testing.T) {
	id, secret, err := ParseClientFile([]byte(`{"installed":{"client_id":"123.apps.googleusercontent.com","client_secret":"s3cret","redirect_uris":["http://localhost"]}}`))
	if err != nil || id != "123.apps.googleusercontent.com" || secret != "s3cret" {
		t.Fatalf("%q %q %v", id, secret, err)
	}
	if _, _, err := ParseClientFile([]byte(`{"web":{"client_id":"x","client_secret":"y"}}`)); err == nil || !strings.Contains(err.Error(), "Desktop") {
		t.Fatalf("web client accepted: %v", err)
	}
}

func TestConsentListenAddressKeepsLoopbackRedirect(t *testing.T) {
	f := newFakeConsent(t)
	c := f.consent(t, "", nil)
	c.Listen = "0.0.0.0:0"
	if _, err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.gotForm.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Fatalf("redirect = %q", f.gotForm.Get("redirect_uri"))
	}
}
