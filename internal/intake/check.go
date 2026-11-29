package intake

import (
	"context"
	"fmt"
	"strings"
	"time"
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
// only, never addresses or content.
func FormatCheck(rows []CheckRow) string {
	var b strings.Builder
	source := ""
	for _, r := range rows {
		if r.Source != source {
			source = r.Source
			fmt.Fprintf(&b, "%s\n", source)
		}
		what := "address route"
		if r.Kind == "label" {
			what = "label " + r.Label
		}
		fmt.Fprintf(&b, "  %-24s %-28s ", r.Route+" → "+r.Handler, "("+what+fmt.Sprintf(", %dd)", r.WindowDay))
		if r.Err != "" {
			fmt.Fprintf(&b, "✗ %s\n", r.Err)
			continue
		}
		fmt.Fprintf(&b, "%d matching, %d not yet handled\n", r.Matching, r.Unhandled)
	}
	return b.String()
}
