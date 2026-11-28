// Package handler holds intake's handlers: each hands a message to the
// package that owns that job, over HTTP, and interprets nothing beyond
// what that package's API needs.
//
//	capture     → the capture webhook (Scheff's n8n), as capture_email did
//	research    → the research-create webhook, parsed as research_intake did
//	newsletter  → scheff-reader's POST /api/v1/newsletter
//
// A 2xx is delivered. A 4xx (other than 408 and 429) can never succeed,
// so it is a rejection (intake.Reject: recorded, not retried); anything
// else is retried on the next poll. Response bodies are never read into
// errors or logs, since they may echo message content.
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/intake"
)

func validate(name, rawURL, token string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s: URL must be http(s)://host/…", name)
	}
	if len(token) < 16 {
		return fmt.Errorf("%s: token must be at least 16 characters", name)
	}
	return nil
}

func newClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		// A redirect is a misconfiguration; never re-send a message (or
		// its token) somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func post(ctx context.Context, c *http.Client, rawURL string, header http.Header, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return intake.Reject(fmt.Errorf("encode: %w", err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("post: %w", ue.Err)
		}
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests:
		return intake.Reject(fmt.Errorf("HTTP %d", code))
	default:
		return fmt.Errorf("HTTP %d", code)
	}
}
