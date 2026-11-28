// Package gmail is intake's read-only Gmail transport: a refresh-token
// client (gmail.readonly only) that lists message ids for a query and
// fetches one message, decoded the way the n8n intake workflows did.
//
// It never sends, modifies, labels or deletes, and has no code path
// that could: the only requests are GETs to messages.list and
// messages.get. A token granted any scope beyond gmail.readonly is
// refused. Tokens never appear in errors or logs.
package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
)

const (
	// Scope is the only scope intake asks for or accepts.
	Scope           = "https://www.googleapis.com/auth/gmail.readonly"
	DefaultTokenURL = "https://oauth2.googleapis.com/token"
	DefaultAPIBase  = "https://gmail.googleapis.com/gmail/v1/users/me"

	maxPages        = 10       // 1000 ids per query
	maxMessageBytes = 50 << 20 // a 25 MB message, base64-encoded, with room
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Client is the Gmail transport (intake.Transport).
type Client struct {
	ClientID, ClientSecret, RefreshToken string

	TokenURL string // default DefaultTokenURL
	APIBase  string // default DefaultAPIBase
	HTTP     *http.Client
	Now      func() time.Time

	mu     sync.Mutex
	access string
	expiry time.Time
}

// Validate checks the credentials are all present.
func (c *Client) Validate() error {
	if c.ClientID == "" || c.ClientSecret == "" || c.RefreshToken == "" {
		return errors.New("gmail: client id, client secret and refresh token are all required (run scheff-intake auth for the token)")
	}
	return nil
}

func (c *Client) Name() string { return "gmail" }

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) client() *http.Client {
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return c.HTTP
}

// netErr drops the request URL from a transport error.
func netErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// tokenResponse is the token endpoint's answer (refresh or exchange).
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

// postToken calls the token endpoint and checks the granted scope.
func postToken(ctx context.Context, hc *http.Client, tokenURL string, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gmail token: %w", netErr(err))
	}
	defer resp.Body.Close()
	var tr tokenResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&tr)
	if resp.StatusCode != http.StatusOK || tr.AccessToken == "" {
		msg := fmt.Sprintf("gmail token: HTTP %d", resp.StatusCode)
		if tr.Error != "" {
			msg += " " + tr.Error
			if tr.Description != "" {
				msg += " (" + tr.Description + ")"
			}
		}
		if tr.Error == "invalid_grant" {
			msg += ": the refresh token was revoked or has expired; run scheff-intake auth again"
		}
		return nil, errors.New(msg)
	}
	if err := checkScope(tr.Scope); err != nil {
		return nil, err
	}
	return &tr, nil
}

// checkScope refuses anything but exactly gmail.readonly. (An empty
// scope, which Google doesn't send, is refused too.)
func checkScope(scope string) error {
	f := strings.Fields(scope)
	if len(f) != 1 || f[0] != Scope {
		return fmt.Errorf("gmail token: granted scope %q, want only gmail.readonly; refusing it (revoke the grant and run scheff-intake auth again)", scope)
	}
	return nil
}

func (c *Client) token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != "" && c.now().Before(c.expiry.Add(-time.Minute)) {
		return c.access, nil
	}
	tr, err := postToken(ctx, c.client(), orDefault(c.TokenURL, DefaultTokenURL), url.Values{
		"grant_type": {"refresh_token"}, "client_id": {c.ClientID},
		"client_secret": {c.ClientSecret}, "refresh_token": {c.RefreshToken},
	})
	if err != nil {
		return "", err
	}
	c.access = tr.AccessToken
	c.expiry = c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	return c.access, nil
}

func (c *Client) forget() {
	c.mu.Lock()
	c.access = ""
	c.mu.Unlock()
}

// get GETs an API path into out, refreshing the token once on a 401.
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	u := orDefault(c.APIBase, DefaultAPIBase) + path + "?" + q.Encode()
	for attempt := 0; ; attempt++ {
		tok, err := c.token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := c.client().Do(req)
		if err != nil {
			return fmt.Errorf("gmail: %w", netErr(err))
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			c.forget()
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var e struct {
				Error struct {
					Status string `json:"status"`
				} `json:"error"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&e)
			msg := fmt.Sprintf("gmail: HTTP %d", resp.StatusCode)
			if e.Error.Status != "" {
				msg += " " + e.Error.Status
			}
			return errors.New(msg)
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxMessageBytes)).Decode(out); err != nil {
			return fmt.Errorf("gmail: decode response: %w", err)
		}
		return nil
	}
}

// List returns the ids of messages matching a Gmail search query,
// newest first, at most 1000.
func (c *Client) List(ctx context.Context, query string) ([]string, error) {
	var ids []string
	pageToken := ""
	for page := 0; page < maxPages; page++ {
		q := url.Values{"q": {query}, "maxResults": {"100"}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var res struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := c.get(ctx, "/messages", q, &res); err != nil {
			return nil, err
		}
		for _, m := range res.Messages {
			if idRe.MatchString(m.ID) {
				ids = append(ids, m.ID)
			}
		}
		if res.NextPageToken == "" {
			break
		}
		pageToken = res.NextPageToken
	}
	return ids, nil
}

type part struct {
	MimeType string           `json:"mimeType"`
	Headers  []message.Header `json:"headers"`
	Body     struct {
		Data string `json:"data"`
	} `json:"body"`
	Parts []part `json:"parts"`
}

// Get fetches one message (format=full) and decodes it.
func (c *Client) Get(ctx context.Context, id string) (*message.Message, error) {
	if !idRe.MatchString(id) {
		return nil, errors.New("gmail: invalid message id")
	}
	var raw struct {
		ID           string   `json:"id"`
		ThreadID     string   `json:"threadId"`
		LabelIDs     []string `json:"labelIds"`
		Snippet      string   `json:"snippet"`
		InternalDate string   `json:"internalDate"`
		Payload      part     `json:"payload"`
	}
	if err := c.get(ctx, "/messages/"+id, url.Values{"format": {"full"}}, &raw); err != nil {
		return nil, err
	}
	m := &message.Message{ID: raw.ID, ThreadID: raw.ThreadID, Labels: raw.LabelIDs, Headers: raw.Payload.Headers, Snippet: raw.Snippet}
	if m.ID == "" {
		m.ID = id
	}
	if ms, err := strconv.ParseInt(raw.InternalDate, 10, 64); err == nil {
		m.Internal = time.UnixMilli(ms)
	}
	m.TextPlain, m.TextHTML = bodies(&raw.Payload)
	return m, nil
}

// bodies returns the first text/plain and text/html parts that carry
// data, depth-first with the payload itself first (as the workflows'
// parts() walk did).
func bodies(p *part) (plain, html string) {
	var walk func(p *part)
	var gotPlain, gotHTML bool
	walk = func(p *part) {
		if p.Body.Data != "" {
			if p.MimeType == "text/plain" && !gotPlain {
				plain, gotPlain = decode(p.Body.Data), true
			}
			if p.MimeType == "text/html" && !gotHTML {
				html, gotHTML = decode(p.Body.Data), true
			}
		}
		for i := range p.Parts {
			walk(&p.Parts[i])
		}
	}
	walk(p)
	return plain, html
}

// decode is base64url (padding optional) to UTF-8, invalid sequences
// replaced, as Buffer.from(…, 'base64').toString('utf8') did.
func decode(s string) string {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(b), "�")
}
