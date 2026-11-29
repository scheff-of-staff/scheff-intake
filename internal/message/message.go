// Package message is intake's transport-neutral view of one inbound
// message. A transport (Gmail today) fills it in; handlers read only
// what they need. Everything in a message is untrusted input.
package message

import (
	"regexp"
	"strings"
	"time"
)

// Header is one name/value pair, in transport order.
type Header struct{ Name, Value string }

// Message is one inbound message.
type Message struct {
	ID        string   // transport-local id; "<source>:<id>" for a named source
	Source    string   // the source's name; "" for the default source
	ThreadID  string   // transport-local thread id, if any
	Labels    []string // transport label ids
	Headers   []Header
	Snippet   string // the transport's short plain-text preview
	TextPlain string // decoded text/plain body, if any
	TextHTML  string // decoded text/html body, if any
	Internal  time.Time
}

// Header returns the first header with that name, compared as
// toLowerCase() does (not Unicode case folding).
func (m *Message) Header(name string) string {
	want := strings.ToLower(name)
	for _, h := range m.Headers {
		if strings.ToLower(h.Name) == want {
			return h.Value
		}
	}
	return ""
}

var (
	styleRe  = regexp.MustCompile(`(?is)<style.*?</style>`)
	scriptRe = regexp.MustCompile(`(?is)<script.*?</script>`)
	tagRe    = regexp.MustCompile(`<[^>]+>`)
	spaceRe  = regexp.MustCompile(`[` + JSSpace + `]+`)
)

// Body is the plain-text body, or the HTML body reduced to text the way
// the n8n intake workflows did (style/script dropped, tags to spaces,
// five entities decoded, whitespace collapsed).
func (m *Message) Body() string {
	if m.TextPlain != "" {
		return m.TextPlain
	}
	if m.TextHTML == "" {
		return ""
	}
	s := styleRe.ReplaceAllString(m.TextHTML, "")
	s = scriptRe.ReplaceAllString(s, "")
	s = tagRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	return TrimJS(spaceRe.ReplaceAllString(s, " "))
}
