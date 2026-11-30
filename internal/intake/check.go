package intake

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// CheckRow is what one route's search finds right now.
type CheckRow struct {
	Source    string
	Route     string // the route key, as in errors and status
	Handler   string
	Kind      string // "label" or "address"
	Label     string // for label routes; address routes never show the address
	WindowDay int
	Matching  int // messages the search finds in the window
	Unhandled int // of those, not yet in the record (the next poll's work)
	Err       string
}

// Check runs every route's search and counts what it finds, without
// fetching, delivering or recording anything. It answers "what would
// this route pick up?" when mail doesn't show up.
func (p *Poller) Check(ctx context.Context) []CheckRow {
	var rows []CheckRow
	for _, src := range p.sources() {
		for _, r := range src.Routes {
			row := CheckRow{Source: src.Name, Route: routeKey(src.Name, r.Handler), Handler: r.Handler,
				WindowDay: int(r.Window / (24 * time.Hour))}
			if r.To != "" {
				row.Kind = "address"
			} else {
				row.Kind, row.Label = "label", r.Label
			}
			ids, err := src.Transport.List(ctx, r.Query())
			if err != nil {
				row.Err = err.Error()
				rows = append(rows, row)
				continue
			}
			row.Matching = len(ids)
			for _, id := range ids {
				if !p.State.Seen(row.Route, src.Transport.Name()+":"+id) {
					row.Unhandled++
				}
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// FormatCheck renders Check's rows for a terminal: names and counts
// only, never addresses or content. Each column is as wide as its
// longest entry, so long route names don't push their row out of line.
func FormatCheck(rows []CheckRow) string {
	names := make([]string, len(rows))
	windows := make([]string, len(rows))
	nameW, windowW := 0, 0
	for i, r := range rows {
		what := "address route"
		if r.Kind == "label" {
			what = "label " + r.Label
		}
		names[i] = r.Route + " → " + r.Handler
		windows[i] = fmt.Sprintf("(%s, %dd)", what, r.WindowDay)
		nameW = max(nameW, utf8.RuneCountInString(names[i]))
		windowW = max(windowW, utf8.RuneCountInString(windows[i]))
	}
	var b strings.Builder
	source := ""
	for i, r := range rows {
		if r.Source != source {
			source = r.Source
			fmt.Fprintf(&b, "%s\n", source)
		}
		fmt.Fprintf(&b, "  %s  %s  ", pad(names[i], nameW), pad(windows[i], windowW))
		if r.Err != "" {
			fmt.Fprintf(&b, "✗ %s\n", r.Err)
			continue
		}
		fmt.Fprintf(&b, "%d matching, %d not yet handled\n", r.Matching, r.Unhandled)
	}
	return b.String()
}

// pad right-pads s with spaces to width runes.
func pad(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}
