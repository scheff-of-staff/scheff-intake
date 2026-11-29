package intake

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
	"github.com/scheff-of-staff/scheff-intake/internal/route"
	"github.com/scheff-of-staff/scheff-intake/internal/state"
)

var t0 = time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)

// fakeTransport serves messages by label query.
type fakeTransport struct {
	mu      sync.Mutex
	byQuery map[string][]string
	msgs    map[string]*message.Message
	gets    int
	listErr error
	block   chan struct{} // when set, List waits on it
}

func (f *fakeTransport) Name() string { return "gmail" }
func (f *fakeTransport) List(ctx context.Context, query string) ([]string, error) {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.byQuery[query], nil
}
func (f *fakeTransport) Get(_ context.Context, id string) (*message.Message, error) {
	f.mu.Lock()
	f.gets++
	f.mu.Unlock()
	m, ok := f.msgs[id]
	if !ok {
		return nil, errors.New("gmail: no such message")
	}
	return m, nil
}

type fakeHandler struct {
	mu        sync.Mutex
	delivered []string
	failOn    map[string]bool
}

func (h *fakeHandler) Deliver(_ context.Context, m *message.Message) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failOn[m.ID] {
		return errors.New("sink HTTP 503")
	}
	h.delivered = append(h.delivered, m.ID)
	return nil
}

func setup(t *testing.T) (*Poller, *fakeTransport, *fakeHandler, *fakeHandler, *state.Store) {
	t.Helper()
	routes, err := route.Parse("Scheff/Capture=capture:7d;Scheff/Research=research:14d")
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ft := &fakeTransport{
		byQuery: map[string][]string{
			routes[0].Query(): {"m1", "m2", "both"},
			routes[1].Query(): {"m3", "both"},
		},
		msgs: map[string]*message.Message{
			"m1": {ID: "m1"}, "m2": {ID: "m2"}, "m3": {ID: "m3"}, "both": {ID: "both"},
		},
	}
	capture, research := &fakeHandler{}, &fakeHandler{}
	p := &Poller{Routes: routes, Transport: ft, State: st,
		Handlers: map[string]Handler{"capture": capture, "research": research},
		Now:      func() time.Time { return t0 }}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	return p, ft, capture, research, st
}

func TestPollDeliversNewOnce(t *testing.T) {
	p, ft, capture, research, st := setup(t)
	s, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(capture.delivered, ",") != "m1,m2,both" || strings.Join(research.delivered, ",") != "m3,both" {
		t.Fatalf("capture %v research %v", capture.delivered, research.delivered)
	}
	if s.Delivered != 5 || s.New != 5 || s.Failed != 0 {
		t.Fatalf("stats %+v", s)
	}
	if ft.gets != 4 {
		t.Fatalf("fetched %d messages, want 4 (one Get per message per poll)", ft.gets)
	}
	if !st.Seen("capture", "gmail:m1") || !st.Seen("research", "gmail:both") {
		t.Fatal("not recorded")
	}
	s, _ = p.Poll(context.Background(), nil)
	if s.New != 0 || len(capture.delivered) != 3 {
		t.Fatalf("second poll redelivered: %+v %v", s, capture.delivered)
	}
}

func TestFailedDeliveryRetriedNextPoll(t *testing.T) {
	p, _, capture, _, st := setup(t)
	capture.failOn = map[string]bool{"m2": true}
	s, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Failed != 1 || st.Seen("capture", "gmail:m2") || len(s.Errors) != 1 || !strings.Contains(s.Errors[0], "capture gmail:m2: sink HTTP 503") {
		t.Fatalf("stats %+v", s)
	}
	capture.failOn = nil
	s, _ = p.Poll(context.Background(), nil)
	if s.Delivered != 1 || !st.Seen("capture", "gmail:m2") {
		t.Fatalf("retry: %+v", s)
	}
}

func TestAdoptMarksWithoutDelivering(t *testing.T) {
	p, _, capture, research, st := setup(t)
	s, err := p.Poll(context.Background(), []string{"capture", "research"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Adopted != 5 || len(capture.delivered)+len(research.delivered) != 0 {
		t.Fatalf("adopt: %+v", s)
	}
	if !st.Seen("capture", "gmail:m1") {
		t.Fatal("adopted message not recorded")
	}
	if s, _ := p.Poll(context.Background(), nil); s.New != 0 {
		t.Fatalf("adopted messages delivered later: %+v", s)
	}
}

func TestListErrorRecordedOtherRoutesContinue(t *testing.T) {
	p, ft, _, research, _ := setup(t)
	ft.byQuery[p.Routes[0].Query()] = nil
	delete(ft.msgs, "m3")
	s, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Failed != 1 || strings.Join(research.delivered, ",") != "both" {
		t.Fatalf("stats %+v research %v", s, research.delivered)
	}
}

func TestMaxPerPoll(t *testing.T) {
	p, _, capture, research, _ := setup(t)
	p.MaxPerPoll = 2
	s, _ := p.Poll(context.Background(), nil)
	if s.Delivered != 2 || len(capture.delivered)+len(research.delivered) != 2 || !s.Capped {
		t.Fatalf("capped poll: %+v", s)
	}
}

func TestValidateUnknownHandler(t *testing.T) {
	routes, _ := route.Parse("Scheff/Capture=capture;Scheff/X=nope")
	st, _ := state.Open(filepath.Join(t.TempDir(), "s.json"))
	p := &Poller{Routes: routes, Transport: &fakeTransport{}, State: st, Handlers: map[string]Handler{"capture": &fakeHandler{}}}
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v", err)
	}
	p = &Poller{Routes: routes[:1], State: st, Handlers: map[string]Handler{"capture": &fakeHandler{}}}
	if err := p.Validate(); err == nil {
		t.Fatal("nil transport accepted")
	}
}

func TestPollCancelled(t *testing.T) {
	p, _, capture, _, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Poll(ctx, nil); !errors.Is(err, context.Canceled) || len(capture.delivered) != 0 {
		t.Fatalf("err %v delivered %v", err, capture.delivered)
	}
}

func TestRunnerSingleFlight(t *testing.T) {
	p, ft, _, _, _ := setup(t)
	ft.block = make(chan struct{})
	r := NewRunner(p, time.Minute)
	if !r.Start(nil) {
		t.Fatal("first start refused")
	}
	if r.Start(nil) || !r.Status().Running {
		t.Fatal("second start accepted while running")
	}
	close(ft.block)
	deadline := time.Now().Add(5 * time.Second)
	for r.Status().Running {
		if time.Now().After(deadline) {
			t.Fatal("poll never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := r.Status()
	if st.Last == nil || st.Last.Delivered != 5 || st.LastErr != "" || st.LastFinished.IsZero() {
		t.Fatalf("status %+v", st)
	}
}

type rejectingHandler struct{ calls int }

func (h *rejectingHandler) Deliver(context.Context, *message.Message) error {
	h.calls++
	return Reject(errors.New("sink HTTP 400"))
}

func TestRejectedIsRecordedNotRetried(t *testing.T) {
	p, _, _, _, st := setup(t)
	rh := &rejectingHandler{}
	p.Handlers["research"] = rh
	s, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Rejected != 2 || s.Failed != 0 || s.Delivered != 3 || len(s.Errors) != 2 || !strings.Contains(s.Errors[0], "research gmail:m3: rejected: sink HTTP 400") {
		t.Fatalf("stats %+v", s)
	}
	if !st.Seen("research", "gmail:m3") {
		t.Fatal("rejected message not recorded")
	}
	s, _ = p.Poll(context.Background(), nil)
	if rh.calls != 2 || s.New != 0 {
		t.Fatalf("rejected message retried: calls %d stats %+v", rh.calls, s)
	}
}

func TestRejectWraps(t *testing.T) {
	base := errors.New("boom")
	err := Reject(base)
	if !IsRejected(err) || !errors.Is(err, base) || IsRejected(base) || Reject(nil) != nil {
		t.Fatal("Reject/IsRejected")
	}
	if !IsRejected(fmt.Errorf("wrapped: %w", err)) {
		t.Fatal("wrapped rejection not seen")
	}
}

func TestAdoptSomeRoutesDeliversTheRest(t *testing.T) {
	p, _, capture, research, st := setup(t)
	s, err := p.Poll(context.Background(), []string{"capture"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Adopted != 3 || len(capture.delivered) != 0 || strings.Join(research.delivered, ",") != "m3,both" {
		t.Fatalf("stats %+v capture %v research %v", s, capture.delivered, research.delivered)
	}
	if !st.Seen("capture", "gmail:m1") || !st.Seen("research", "gmail:m3") {
		t.Fatal("not recorded")
	}
}

func TestRunnerReportsAdoptedRoutes(t *testing.T) {
	p, _, _, _, _ := setup(t)
	r := NewRunner(p, time.Minute)
	if got := strings.Join(r.Handlers(), ","); got != "capture,research" {
		t.Fatalf("handlers %q", got)
	}
	if !r.Start([]string{"research"}) {
		t.Fatal("not started")
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.Status().Running {
		if time.Now().After(deadline) {
			t.Fatal("never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := strings.Join(r.Status().LastAdopt, ","); got != "research" {
		t.Fatalf("last adopt %q", got)
	}
}

func TestPerRouteCounts(t *testing.T) {
	p, ft, _, research, _ := setup(t)
	research.failOn = map[string]bool{"m3": true}
	s, err := p.Poll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []RouteStats{
		{Source: DefaultSource, Route: "capture", Label: "Scheff/Capture", Handler: "capture", Listed: 3, New: 3, Delivered: 3},
		{Source: DefaultSource, Route: "research", Label: "Scheff/Research", Handler: "research", Listed: 2, New: 2, Delivered: 1, Failed: 1},
	}
	if len(s.ByRoute) != 2 || s.ByRoute[0] != want[0] || s.ByRoute[1] != want[1] {
		t.Fatalf("by route %+v", s.ByRoute)
	}
	if s.Listed != 5 || s.New != 5 || s.Delivered != 4 || s.Failed != 1 || s.Routes != 2 {
		t.Fatalf("totals %+v", s)
	}

	// A route whose listing fails shows it on that route.
	ft.listErr = errors.New("gmail: HTTP 503")
	s, _ = p.Poll(context.Background(), nil)
	if s.ByRoute[0].Failed != 1 || s.ByRoute[0].Listed != 0 || s.Failed != 2 {
		t.Fatalf("list failure %+v", s)
	}
}

func TestPerRouteCapAndAdopt(t *testing.T) {
	p, _, _, _, _ := setup(t)
	p.MaxPerPoll = 4
	s, err := p.Poll(context.Background(), []string{"capture"})
	if err != nil {
		t.Fatal(err)
	}
	c, r := s.ByRoute[0], s.ByRoute[1]
	if c.Adopted != 3 || c.Capped || r.Delivered != 1 || !r.Capped || !s.Capped || s.Adopted != 3 || s.Delivered != 1 {
		t.Fatalf("by route %+v totals %+v", s.ByRoute, s)
	}
}
