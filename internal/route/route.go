// Package route is intake's dispatch table: which transport label goes
// to which handler, and how far back to look.
//
//	INTAKE_ROUTES="Scheff/Capture=capture:7d;Scheff/Research=research:14d;Scheff/Reading=newsletter:14d"
package route

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultWindow is used when a route gives none.
const DefaultWindow = 14 * 24 * time.Hour

const maxWindowDays = 90

var (
	handlerRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	labelRe   = regexp.MustCompile(`^[A-Za-z0-9 _./+-]{1,100}$`)
	windowRe  = regexp.MustCompile(`^([0-9]{1,3})d$`)
)

// Route sends messages carrying Label to Handler, looking back Window.
type Route struct {
	Label   string // match a label; or
	To      string // match mail delivered to this address (set by the sources file)
	Handler string
	Window  time.Duration
}

// Query is the Gmail search for this route, in the form Gmail's own
// search box uses (and the n8n workflows used): the label unquoted,
// spaces written as "-".
func (r Route) Query() string {
	days := int(r.Window.Hours() / 24)
	if r.To != "" {
		// Any of To, Cc or Delivered-To ({…} is Gmail's OR): mail an
		// account sends to its own address has no Delivered-To header,
		// and forwarded or Bcc'd mail has only that.
		return fmt.Sprintf(`{to:%[1]s cc:%[1]s deliveredto:%[1]s} newer_than:%[2]dd`, r.To, days)
	}
	return fmt.Sprintf(`label:%s newer_than:%dd`, strings.ReplaceAll(r.Label, " ", "-"), days)
}

// Parse reads "label=handler[:Nd];…". Labels are unique.
func Parse(s string) ([]Route, error) {
	var out []Route
	seen := map[string]bool{}
	for _, entry := range strings.Split(s, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		label, rest, ok := strings.Cut(entry, "=")
		label = strings.TrimSpace(label)
		if !ok || !labelRe.MatchString(label) {
			return nil, fmt.Errorf("route %q: want label=handler[:Nd]", entry)
		}
		handler, window, _ := strings.Cut(rest, ":")
		handler, window = strings.TrimSpace(handler), strings.TrimSpace(window)
		if !handlerRe.MatchString(handler) {
			return nil, fmt.Errorf("route %q: invalid handler name", entry)
		}
		r := Route{Label: label, Handler: handler, Window: DefaultWindow}
		if window != "" {
			m := windowRe.FindStringSubmatch(window)
			if m == nil {
				return nil, fmt.Errorf("route %q: window must look like 7d", entry)
			}
			days, _ := strconv.Atoi(m[1])
			if days < 1 || days > maxWindowDays {
				return nil, fmt.Errorf("route %q: window must be 1–%d days", entry, maxWindowDays)
			}
			r.Window = time.Duration(days) * 24 * time.Hour
		}
		if seen[label] {
			return nil, fmt.Errorf("route %q: label listed twice", entry)
		}
		seen[label] = true
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, errors.New("no routes configured")
	}
	return out, nil
}
