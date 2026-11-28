package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
)

// Newsletter hands the whole message to scheff-reader, which owns the
// allowlist, story extraction and its own seen record. A repeat
// delivery is harmless: the reader answers "already seen".
type Newsletter struct {
	URL   string // e.g. http://scheff-reader:8446/api/v1/newsletter
	Token string // READER_INTAKE_TOKEN
	HTTP  *http.Client
}

func (n *Newsletter) Validate() error { return validate("newsletter", n.URL, n.Token) }

func (n *Newsletter) Deliver(ctx context.Context, m *message.Message) error {
	if n.HTTP == nil {
		// The reader waits on a model call (up to two minutes).
		n.HTTP = newClient(180 * time.Second)
	}
	return post(ctx, n.HTTP, n.URL, http.Header{"Authorization": {"Bearer " + n.Token}}, map[string]string{
		"id": m.ID, "from": m.Header("From"), "subject": m.Header("Subject"),
		"text_plain": m.TextPlain, "text_html": m.TextHTML,
	})
}
