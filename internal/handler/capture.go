package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/intake"
	"github.com/scheff-of-staff/scheff-intake/internal/message"
)

// Capture posts a capture built from sender, subject and the
// transport's snippet (never the body) to the capture webhook, exactly
// as the capture_email workflow composed it:
//
//	From: <from, 200 chars>
//	Subject: <subject, 200 chars>
//
//	<snippet, 1800 chars>
type Capture struct {
	URL   string // e.g. http://n8n:5678/webhook/capture
	Token string // the webhook's X-Scheff-Token
	HTTP  *http.Client
}

func (c *Capture) Validate() error { return validate("capture", c.URL, c.Token) }

// CaptureText is the capture's text ("" for an empty message).
func CaptureText(m *message.Message) string {
	from := message.SliceJS(m.Header("From"), 200)
	subject := message.SliceJS(m.Header("Subject"), 200)
	text := ""
	if from != "" {
		text += "From: " + from + "\n"
	}
	if subject != "" {
		text += "Subject: " + subject + "\n\n"
	} else {
		text += "\n"
	}
	return message.TrimJS(text + message.SliceJS(m.Snippet, 1800))
}

func (c *Capture) Deliver(ctx context.Context, m *message.Message) error {
	text := CaptureText(m)
	if text == "" {
		return intake.Reject(errors.New("empty message"))
	}
	if c.HTTP == nil {
		c.HTTP = newClient(90 * time.Second)
	}
	body := map[string]string{"text": text, "source": "capture-email", "source_email_id": m.ID}
	if m.Source != "" {
		body["source_mailbox"] = m.Source
	}
	return post(ctx, c.HTTP, c.URL, http.Header{"X-Scheff-Token": {c.Token}}, body)
}
