package intake

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
	"github.com/scheff-of-staff/scheff-intake/internal/route"
	"github.com/scheff-of-staff/scheff-intake/internal/state"
)

// recHandler records the messages it was given (copies).
type recHandler struct{ got []message.Message }

func (h *recHandler) Deliver(_ context.Context, m *message.Message) error {
	h.got = append(h.got, *m)
	return nil
}

func twoSources(t *testing.T, sideBackfill bool) (*Poller, *fakeTransport, *fakeTransport, *recHandler, *state.Store) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cap7 := route.Route{Label: "Scheff/Capture", Handler: "capture", Window: 7 * 24 * time.Hour}
	sideCap := route.Route{To: "assistant+capture@example.org", Handler: "capture", Window: 7 * 24 * time.Hour}
	personal := &fakeTransport{byQuery: map[string][]string{cap7.Query(): {"p1"}}, msgs: map[string]*message.Message{"p1": {ID: "p1"}}}
	side := &fakeTransport{byQuery: map[string][]string{sideCap.Query(): {"s1"}}, msgs: map[string]*message.Message{"s1": {ID: "s1"}}}
	h := &recHandler{}
	p := &Poller{
		Sources: []Source{
			{Name: "default", Transport: personal, Routes: []route.Route{cap7}, Backfill: true},
			{Name: "side", Transport: side, Routes: []route.Route{sideCap}, Backfill: sideBackfill},
		},
		Handlers: map[string]Handler{"capture": h},
		State:    st,
		Now:      func() time.Time { return t0 },
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	return p, personal, side, h, st
}

func TestPollSourcesKeysAndIDs(t *testing.T) {
	p, _, _, h, st := twoSources(t, true)
	stats, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Delivered != 2 || len(h.got) != 2 {
		t.Fatalf("stats = %+v, got %+v", stats, h.got)
	}
	byID := map[string]message.Message{}
	for _, m := range h.got {
		byID[m.ID] = m
	}
	if m, ok := byID["p1"]; !ok || m.Source != "" {
		t.Fatalf("default source message changed: %+v", byID)
	}
	if m, ok := byID["side:s1"]; !ok || m.Source != "side" {
		t.Fatalf("side message not prefixed/sourced: %+v", byID)
	}
	if !st.Seen("capture", "gmail:p1") || !st.Seen("side/capture", "gmail:s1") || st.Seen("capture", "gmail:s1") {
		t.Fatal("state keys wrong")
	}
	if stats.ByRoute[1].Source != "side" || stats.ByRoute[0].Source != "default" {
		t.Fatalf("route stats = %+v", stats.ByRoute)
	}
	// A second poll delivers nothing.
	again, _ := p.Poll(context.Background(), nil)
	if again.Delivered != 0 || again.New != 0 {
		t.Fatalf("second poll = %+v", again)
	}
}

func TestNewSourceStartsFromNow(t *testing.T) {
	p, _, side, h, st := twoSources(t, false)
	stats, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.got) != 1 || h.got[0].ID != "p1" {
		t.Fatalf("delivered %+v; the new source's backlog should be adopted", h.got)
	}
	if !st.Seen("side/capture", "gmail:s1") || stats.Adopted != 1 {
		t.Fatalf("backlog not adopted: %+v", stats)
	}
	// Mail arriving after that is delivered.
	side.byQuery[p.Sources[1].Routes[0].Query()] = []string{"s1", "s2"}
	side.msgs["s2"] = &message.Message{ID: "s2"}
	_, _ = p.Poll(context.Background(), nil)
	if len(h.got) != 2 || h.got[1].ID != "side:s2" {
		t.Fatalf("new mail not delivered: %+v", h.got)
	}
}

func TestNewSourceWithEmptyWindowStillCountsAsStarted(t *testing.T) {
	p, _, side, h, _ := twoSources(t, false)
	side.byQuery[p.Sources[1].Routes[0].Query()] = nil
	_, _ = p.Poll(context.Background(), nil)
	side.byQuery[p.Sources[1].Routes[0].Query()] = []string{"s9"}
	side.msgs["s9"] = &message.Message{ID: "s9"}
	_, _ = p.Poll(context.Background(), nil)
	if len(h.got) != 2 || h.got[1].ID != "side:s9" {
		t.Fatalf("first real message after an empty start was adopted, not delivered: %+v", h.got)
	}
}

func TestFailingSourceDoesntStopOthers(t *testing.T) {
	p, personal, _, h, _ := twoSources(t, true)
	personal.listErr = errors.New("invalid_grant")
	stats, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.got) != 1 || h.got[0].ID != "side:s1" {
		t.Fatalf("delivered %+v", h.got)
	}
	if len(stats.Errors) != 1 || !strings.HasPrefix(stats.Errors[0], "capture: list") {
		t.Fatalf("errors = %q", stats.Errors)
	}
}

func TestSourcesValidate(t *testing.T) {
	p, _, _, _, _ := twoSources(t, true)
	p.Sources = append(p.Sources, Source{Name: "side", Transport: &fakeTransport{}, Routes: p.Sources[1].Routes})
	if err := p.Validate(); err == nil {
		t.Fatal("duplicate source name accepted")
	}
	p.Sources = p.Sources[:2]
	p.Sources[1].Routes = []route.Route{{Label: "X", Handler: "nope", Window: time.Hour}}
	if err := p.Validate(); err == nil {
		t.Fatal("unknown handler accepted")
	}
}

func TestRunnerHandlersAcrossSources(t *testing.T) {
	p, _, _, _, _ := twoSources(t, true)
	if got := NewRunner(p, time.Minute).Handlers(); strings.Join(got, ",") != "capture" {
		t.Fatalf("handlers = %v", got)
	}
}

func TestNonBackfillSourceGetsMarkerEvenWithExistingRecord(t *testing.T) {
	// A mailbox moved into a sources file keeps its old record (so it
	// isn't "starting") but must still get start markers, or pruning
	// could empty it and its next mail would be adopted, not delivered.
	p, _, _, h, st := twoSources(t, true)
	p.Sources[1].Backfill = false
	if err := st.Mark("side/capture", "gmail:old", "delivered", t0.Add(-200*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Poll(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if !st.Seen("side/capture", state.StartMarker) {
		t.Fatal("no start marker written for an existing non-backfill source")
	}
	if len(h.got) != 2 {
		t.Fatalf("existing source's new mail should be delivered: %+v", h.got)
	}
	if _, err := st.Prune(120*24*time.Hour, t0.Add(400*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !st.Has("side/capture") {
		t.Fatal("pruning emptied the route despite the marker")
	}
}

func TestCheckCountsWithoutChangingAnything(t *testing.T) {
	p, personal, _, h, st := twoSources(t, true)
	// p1 already handled on the default source; s1 not yet on side.
	if err := st.Mark("capture", "gmail:p1", "delivered", t0); err != nil {
		t.Fatal(err)
	}
	before := st.Count()
	rows := p.Check(context.Background())
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Source != "default" || rows[0].Route != "capture" || rows[0].Matching != 1 || rows[0].Unhandled != 0 || rows[0].Err != "" {
		t.Fatalf("default row = %+v", rows[0])
	}
	if rows[1].Source != "side" || rows[1].Route != "side/capture" || rows[1].Matching != 1 || rows[1].Unhandled != 1 || rows[1].Kind != "address" {
		t.Fatalf("side row = %+v", rows[1])
	}
	if st.Count() != before || len(h.got) != 0 || personal.gets != 0 {
		t.Fatal("check recorded, delivered or fetched something")
	}
	personal.listErr = errors.New("invalid_grant")
	rows = p.Check(context.Background())
	if rows[0].Err == "" || rows[1].Err != "" {
		t.Fatalf("errors = %q / %q", rows[0].Err, rows[1].Err)
	}
}

func TestCheckReportHasNoAddresses(t *testing.T) {
	p, _, _, _, _ := twoSources(t, true)
	out := FormatCheck(p.Check(context.Background()))
	if strings.Contains(out, "@") {
		t.Fatalf("report shows an address:\n%s", out)
	}
	for _, want := range []string{"default", "capture", "side/capture", "1 matching", "1 not yet handled", "label Scheff/Capture", "address route"} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
}

// The window and count columns line up however long a route's name is
// (2026-11-29: "scheff/research → research" pushed its row out of line).
func TestCheckColumnsLineUp(t *testing.T) {
	rows := []CheckRow{
		{Source: "default", Route: "capture", Handler: "capture", Kind: "label", Label: "Scheff/Capture", WindowDay: 7},
		{Source: "default", Route: "newsletter", Handler: "newsletter", Kind: "label", Label: "Scheff/Reading", WindowDay: 14, Matching: 3, Unhandled: 1},
		{Source: "side-project", Route: "side-project/research", Handler: "research", Kind: "address", WindowDay: 14, Matching: 12},
		{Source: "side-project", Route: "side-project/capture", Handler: "capture", Kind: "address", WindowDay: 7, Err: "list: HTTP 401"},
	}
	out := FormatCheck(rows)
	// Rune offsets where the window column ("(") and the result column
	// (the first non-space after ")") start.
	columns := func(line string) (window, result int) {
		r := []rune(line)
		window, result = -1, -1
		for i, c := range r {
			if c == '(' && window < 0 {
				window = i
			}
			if c == ')' {
				j := i + 1
				for j < len(r) && r[j] == ' ' {
					j++
				}
				result = j
				break
			}
		}
		return window, result
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if strings.HasPrefix(line, "  ") { // not a source header
			lines = append(lines, line)
		}
	}
	if len(lines) != len(rows) {
		t.Fatalf("want %d route lines, got %d:\n%s", len(rows), len(lines), out)
	}
	w0, r0 := columns(lines[0])
	for i, line := range lines {
		w, r := columns(line)
		if w != w0 || r != r0 {
			t.Errorf("line %d: columns at %d/%d, first line at %d/%d:\n%s", i+1, w, r, w0, r0, out)
		}
	}
	if !strings.Contains(out, "12 matching, 0 not yet handled") || !strings.Contains(out, "✗ list: HTTP 401") {
		t.Errorf("results missing:\n%s", out)
	}
}
