package handler

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
)

// Research turns a request email into a research project through the
// research-create webhook, parsed as the research_intake workflow did:
//
//	subject   → title; a [brief]|[standard]|[deep] tag sets the level
//	            (default standard); Fwd:/Re: prefixes are dropped
//	budget:   → a "budget: $5" line overrides the level's default
//	            (brief 1, standard 3, deep 8 USD) when 0 < n <= 100
//	validate: → "validate: no" (or off/false/0) turns the validator off
//	URLs      → up to 20 seeds
//	body      → the request, without the budget and validate lines,
//	            at most 4000 characters
//
// It also sends source "email" with the message id and sender, so the
// project records source: research-intake as before (research-create
// accepts these since scheffofstaff P5b; an older one ignores them).
type Research struct {
	URL   string // e.g. http://n8n:5678/webhook/research-create
	Token string // the webhook's X-Scheff-Token
	HTTP  *http.Client
}

func (r *Research) Validate() error { return validate("research", r.URL, r.Token) }

// ResearchRequest is what research-create takes.
type ResearchRequest struct {
	Title     string   `json:"title"`
	Request   string   `json:"request"`
	Level     string   `json:"level"`
	BudgetUSD float64  `json:"budget_usd"`
	Seeds     []string `json:"seeds"`
	Validate  bool     `json:"validate"`

	// Provenance, so the project records where it came from as the
	// research_intake workflow did (source: research-intake, the message
	// id and sender). Set by Deliver, not by parsing.
	Source          string `json:"source,omitempty"`
	SourceEmailID   string `json:"source_email_id,omitempty"`
	SourceEmailFrom string `json:"source_email_from,omitempty"`
	SourceMailbox   string `json:"source_mailbox,omitempty"` // a named source; empty for the default
}

const (
	maxSeeds     = 20
	maxDirective = 4000
	// notEOL is JavaScript's "." (anything but a line terminator).
	notEOL = `[^\n\r\x{2028}\x{2029}]`
	sp     = `[` + message.JSSpace + `]`
)

var (
	defaultBudget = map[string]float64{"brief": 1, "standard": 3, "deep": 8}

	levelRe     = regexp.MustCompile(`(?i)\[(brief|standard|deep)\]`)
	prefixRe    = regexp.MustCompile(`(?i)^(?:(?:fwd?|re)` + sp + `*:` + sp + `*)+`)
	seedRe      = regexp.MustCompile("https?://[^" + message.JSSpace + "<>\"'`)\\]]+")
	seedTrailRe = regexp.MustCompile("[.,;:!?)\\]}'\"`]+$")

	// Anchored at a JavaScript line start by jsLineMatch.
	budgetRe       = regexp.MustCompile(`(?i)\A` + sp + `*budget` + sp + `*:` + sp + `*\$?` + sp + `*([0-9]+(?:\.[0-9]+)?)`)
	budgetLineRe   = regexp.MustCompile(`(?i)\A` + sp + `*budget` + sp + `*:` + notEOL + `*`)
	validateOffRe  = regexp.MustCompile(`(?i)\A` + sp + `*validat(?:e|ion)` + sp + `*:` + sp + `*(?:no|off|false|0)\b`)
	validateLineRe = regexp.MustCompile(`(?i)\A` + sp + `*validat(?:e|ion)` + sp + `*:` + notEOL + `*`)
)

// jsLineMatch finds the leftmost match of an \A-anchored pattern at a
// JavaScript /m line start (the start, or after \n, \r, U+2028, U+2029),
// so CRLF bodies behave as they did in the workflow.
func jsLineMatch(re *regexp.Regexp, s string) []int {
	for p := 0; p <= len(s); {
		if loc := re.FindStringSubmatchIndex(s[p:]); loc != nil {
			for i := range loc {
				if loc[i] >= 0 {
					loc[i] += p
				}
			}
			return loc
		}
		next := strings.IndexAny(s[p:], "\n\r  ")
		if next < 0 {
			return nil
		}
		_, size := firstRune(s[p+next:])
		p += next + size
	}
	return nil
}

func firstRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 0
}

func removeFirstLine(re *regexp.Regexp, s string) string {
	if loc := jsLineMatch(re, s); loc != nil {
		return s[:loc[0]] + s[loc[1]:]
	}
	return s
}

// ParseResearch reads a research request out of a message.
func ParseResearch(m *message.Message) ResearchRequest {
	subject := message.TrimJS(m.Header("Subject"))
	body := m.Body()

	level := "standard"
	if g := levelRe.FindStringSubmatchIndex(subject); g != nil {
		level = strings.ToLower(subject[g[2]:g[3]])
		subject = message.TrimJS(subject[:g[0]] + subject[g[1]:])
	}
	subject = message.TrimJS(prefixRe.ReplaceAllString(subject, ""))
	if subject == "" {
		subject = "Research request"
	}
	req := ResearchRequest{Title: message.SliceJS(subject, 100), Level: level, BudgetUSD: defaultBudget[level], Seeds: []string{}}

	if loc := jsLineMatch(budgetRe, body); loc != nil {
		if n, err := strconv.ParseFloat(body[loc[2]:loc[3]], 64); err == nil && n > 0 && n <= 100 {
			req.BudgetUSD = n
		}
	}
	req.Validate = jsLineMatch(validateOffRe, body) == nil

	seen := map[string]bool{}
	for _, raw := range seedRe.FindAllString(body, -1) {
		u := strings.ReplaceAll(seedTrailRe.ReplaceAllString(raw, ""), ",", "")
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		req.Seeds = append(req.Seeds, u)
		if len(req.Seeds) >= maxSeeds {
			break
		}
	}

	directive := message.TrimJS(removeFirstLine(validateLineRe, removeFirstLine(budgetLineRe, body)))
	if message.LenJS(directive) > maxDirective {
		directive = message.SliceJS(directive, maxDirective) + "…"
	}
	req.Request = directive
	return req
}

func (r *Research) Deliver(ctx context.Context, m *message.Message) error {
	if r.HTTP == nil {
		r.HTTP = newClient(30 * time.Second)
	}
	req := ParseResearch(m)
	req.Source, req.SourceEmailID, req.SourceEmailFrom = "email", m.ID, m.Header("From")
	req.SourceMailbox = m.Source
	return post(ctx, r.HTTP, r.URL, http.Header{"X-Scheff-Token": {r.Token}}, req)
}
