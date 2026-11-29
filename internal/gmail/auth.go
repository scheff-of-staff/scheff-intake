package gmail

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

// DefaultAuthURL is Google's consent page.
const DefaultAuthURL = "https://accounts.google.com/o/oauth2/v2/auth"

// Consent runs the one-time OAuth consent for a Desktop client: a
// loopback redirect on 127.0.0.1 (a random port), PKCE (S256) and a
// random state, offline access for a refresh token, gmail.readonly only.
type Consent struct {
	ClientID, ClientSecret string
	AuthURL, TokenURL      string // defaults DefaultAuthURL, DefaultTokenURL
	HTTP                   *http.Client
	Timeout                time.Duration // default 5 minutes
	// OnURL shows the consent URL to the operator.
	OnURL func(string)
	// Listen is the address the redirect listener binds (default
	// 127.0.0.1:0, a random loopback port). In a container, bind
	// 0.0.0.0:<port> and publish it on the host's 127.0.0.1:<port>; the
	// redirect Google is given is always http://127.0.0.1:<port>/.
	Listen string
}

func randomString() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

type callback struct {
	code string
	err  error
}

// Run waits for the operator to approve in a browser on this machine,
// exchanges the code, and returns the refresh token.
func (c *Consent) Run(ctx context.Context) (string, error) {
	verifier, err := randomString()
	if err != nil {
		return "", err
	}
	state, err := randomString()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	listen := c.Listen
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return "", err
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d/", ln.Addr().(*net.TCPAddr).Port)

	done := make(chan callback, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		var cb callback
		switch {
		case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1:
			cb.err = errors.New("consent: state mismatch; start scheff-intake auth again")
		case q.Get("error") != "":
			cb.err = fmt.Errorf("consent: Google answered %s", q.Get("error"))
		case q.Get("code") == "":
			cb.err = errors.New("consent: no code in the redirect")
		default:
			cb.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if cb.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintln(w, "scheff-intake: consent failed. See the terminal.")
		} else {
			_, _ = fmt.Fprintln(w, "scheff-intake: consent received. You can close this tab and return to the terminal.")
		}
		select {
		case done <- cb:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	authURL := orDefault(c.AuthURL, DefaultAuthURL) + "?" + url.Values{
		"client_id": {c.ClientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {Scope}, "access_type": {"offline"}, "prompt": {"consent"},
		"state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}.Encode()
	if c.OnURL != nil {
		c.OnURL(authURL)
	}

	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	var cb callback
	select {
	case cb = <-done:
	case <-time.After(timeout):
		return "", errors.New("consent: timed out waiting for the browser")
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if cb.err != nil {
		return "", cb.err
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	tr, err := postToken(ctx, hc, orDefault(c.TokenURL, DefaultTokenURL), url.Values{
		"grant_type": {"authorization_code"}, "code": {cb.code}, "redirect_uri": {redirect},
		"client_id": {c.ClientID}, "client_secret": {c.ClientSecret}, "code_verifier": {verifier},
	})
	if err != nil {
		return "", err
	}
	if tr.RefreshToken == "" {
		return "", errors.New("consent: Google returned no refresh token; remove the app's access at myaccount.google.com/permissions and run scheff-intake auth again")
	}
	return tr.RefreshToken, nil
}

// ParseClientFile reads the client JSON Google Cloud Console downloads
// for a Desktop ("installed") OAuth client.
func ParseClientFile(raw []byte) (id, secret string, err error) {
	var f struct {
		Installed *struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"installed"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return "", "", fmt.Errorf("client file: %w", err)
	}
	if f.Installed == nil || f.Installed.ClientID == "" || f.Installed.ClientSecret == "" {
		return "", "", errors.New("client file: not a Desktop app OAuth client (no \"installed\" section)")
	}
	return f.Installed.ClientID, f.Installed.ClientSecret, nil
}
