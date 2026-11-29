// Package intake polls a transport for each route, delivers every new
// message to the route's handler once, and records it.
//
// Delivery is at-least-once: a message is recorded only after its
// handler succeeds, so a failed delivery is retried on the next poll.
// A handler returns Reject(err) when the destination can never accept
// the message (a 4xx, an empty message): it is recorded as rejected and
// not retried.
// Adopt mode records messages without delivering them, for the routes
// named (used once when taking over a mailbox, so mail already handled
// elsewhere isn't delivered again; a route whose destination dedupes on
// its own can be left out and is delivered as usual).
//
// Intake routes; it does not interpret. Handlers hand each message to
// the package that owns that job. Message content is untrusted and is
// never logged: logs and errors carry route names and message keys.
package intake

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/message"
	"github.com/scheff-of-staff/scheff-intake/internal/route"
	"github.com/scheff-of-staff/scheff-intake/internal/state"
)

// Transport lists and fetches messages (Gmail, read-only).
type Transport interface {
	Name() string
	List(ctx context.Context, query string) ([]string, error)
	Get(ctx context.Context, id string) (*message.Message, error)
}

// Handler delivers one message to the package that owns it.
type Handler interface {
	Deliver(ctx context.Context, m *message.Message) error
}

type rejected struct{ err error }

func (r rejected) Error() string { return "rejected: " + r.err.Error() }
func (r rejected) Unwrap() error { return r.err }

// Reject marks a delivery error as permanent (nil stays nil).
func Reject(err error) error {
	if err == nil {
		return nil
	}
	return rejected{err}
}

// IsRejected reports whether err (or anything it wraps) is a rejection.
func IsRejected(err error) bool {
	var r rejected
	return errors.As(err, &r)
}

// DefaultMaxPerPoll bounds one poll's work.
const DefaultMaxPerPoll = 50

// DefaultSource names the single mailbox configured without a sources
// file. Its route keys and message ids are unprefixed, as before
// sources existed, so existing state and downstream records still match.
const DefaultSource = "default"

// Source is one place the poller reads, with its own transport and
// routes.
type Source struct {
	Name      string
	Transport Transport
	Routes    []route.Route
	// Backfill delivers what's in the windows on the source's first
	// poll; otherwise a new source starts from now (its backlog is
	// adopted).
	Backfill bool
}

// Poller runs one pass over every source's routes.
type Poller struct {
	// Sources to read. When empty, Routes and Transport form the single
	// default source (with Backfill, as before sources existed).
	Sources    []Source
	Routes     []route.Route
	Transport  Transport
	Handlers   map[string]Handler
	State      *state.Store
	Now        func() time.Time
	MaxPerPoll int
}

// Stats summarise one poll.
type Stats struct {
	Routes    int      `json:"routes"`
	Listed    int      `json:"listed"`
	New       int      `json:"new"`
	Delivered int      `json:"delivered"`
	Adopted   int      `json:"adopted"`
	Failed    int      `json:"failed"`
	Rejected  int      `json:"rejected"`
	Capped    bool     `json:"capped"`
	Errors    []string `json:"errors"`
	// ByRoute breaks the counts down per route, in route order; the
	// totals above are their sums.
	ByRoute []RouteStats `json:"by_route"`
}

// RouteStats are one route's counts in a poll.
type RouteStats struct {
	Source    string `json:"source"`
	Label     string `json:"label,omitempty"`
	To        string `json:"-"` // an address: never in status output
	Route     string `json:"route"`
	Handler   string `json:"handler"`
	Listed    int    `json:"listed"`
	New       int    `json:"new"`
	Delivered int    `json:"delivered"`
	Adopted   int    `json:"adopted"`
	Failed    int    `json:"failed"`
	Rejected  int    `json:"rejected"`
	Capped    bool   `json:"capped"`
}

// sources returns the configured sources, or the legacy single source.
func (p *Poller) sources() []Source {
	if len(p.Sources) > 0 {
		return p.Sources
	}
	return []Source{{Name: DefaultSource, Transport: p.Transport, Routes: p.Routes, Backfill: true}}
}

// routeKey names a route in the state record and in errors: the
// handler for the default source, "<source>/<handler>" for others.
func routeKey(source, handler string) string {
	if source == DefaultSource {
		return handler
	}
	return source + "/" + handler
}

// Validate checks the wiring before the first poll.
func (p *Poller) Validate() error {
	if p.State == nil {
		return errors.New("intake: no state store")
	}
	names := map[string]bool{}
	for _, src := range p.sources() {
		if src.Transport == nil {
			return fmt.Errorf("intake: source %q has no transport", src.Name)
		}
		if names[src.Name] {
			return fmt.Errorf("intake: source name %q is used twice", src.Name)
		}
		names[src.Name] = true
		for _, r := range src.Routes {
			if p.Handlers[r.Handler] == nil {
				return fmt.Errorf("intake: source %q has a route to unknown handler %q", src.Name, r.Handler)
			}
		}
	}
	return nil
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Poll lists each route, delivers (or, for a handler named in adopt,
// records) every message not yet handled on that route, and returns
// what happened.
// Per-message and per-route failures are in Stats.Errors; the error
// return is for cancellation or a state write failure.
func (p *Poller) Poll(ctx context.Context, adopt []string) (st Stats, err error) {
	adopting := map[string]bool{}
	for _, h := range adopt {
		adopting[h] = true
	}
	st = Stats{Errors: []string{}, ByRoute: []RouteStats{}}
	// Totals are the per-route sums, on every return path.
	defer func() {
		for _, rc := range st.ByRoute {
			st.Listed += rc.Listed
			st.New += rc.New
			st.Delivered += rc.Delivered
			st.Adopted += rc.Adopted
			st.Failed += rc.Failed
			st.Rejected += rc.Rejected
		}
	}()
	limit := p.MaxPerPoll
	if limit <= 0 {
		limit = DefaultMaxPerPoll
	}
	work := 0
	for _, src := range p.sources() {
		// A new source (nothing ever recorded on its routes) starts from
		// now: this poll adopts its backlog, unless it asked to backfill.
		starting := false
		if !src.Backfill {
			starting = true
			for _, r := range src.Routes {
				if p.State.Has(routeKey(src.Name, r.Handler)) {
					starting = false
				}
			}
		}
		fetched := map[string]*message.Message{}
		for _, r := range src.Routes {
			if err := p.pollRoute(ctx, src, r, starting, adopting, fetched, &work, limit, &st); err != nil {
				return st, err
			}
		}
	}
	return st, nil
}

// pollRoute handles one route of one source.
func (p *Poller) pollRoute(ctx context.Context, src Source, r route.Route, starting bool, adopting map[string]bool,
	fetched map[string]*message.Message, work *int, limit int, st *Stats) error {
	rk := routeKey(src.Name, r.Handler)
	st.Routes++
	st.ByRoute = append(st.ByRoute, RouteStats{Source: src.Name, Label: r.Label, To: r.To, Route: rk, Handler: r.Handler})
	rc := &st.ByRoute[len(st.ByRoute)-1]
	if err := ctx.Err(); err != nil {
		return err
	}
	ids, err := src.Transport.List(ctx, r.Query())
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rc.Failed++
		st.Errors = append(st.Errors, fmt.Sprintf("%s: list: %v", rk, err))
		return nil
	}
	// Every source that doesn't backfill keeps a start marker on each
	// route (pruning never removes it), so its record can't be emptied
	// and its next mail mistaken for a new source's backlog.
	if !src.Backfill && !p.State.Seen(rk, state.StartMarker) {
		if err := p.State.Mark(rk, state.StartMarker, "started", p.now()); err != nil {
			return err
		}
	}
	rc.Listed += len(ids)
	{
		for _, id := range ids {
			key := src.Transport.Name() + ":" + id
			if p.State.Seen(rk, key) {
				continue
			}
			if *work >= limit {
				st.Capped, rc.Capped = true, true
				break
			}
			*work++
			rc.New++
			if err := ctx.Err(); err != nil {
				return err
			}
			if starting || adopting[r.Handler] {
				if err := p.State.Mark(rk, key, "adopted", p.now()); err != nil {
					return err
				}
				rc.Adopted++
				continue
			}
			m, ok := fetched[id]
			if !ok {
				if m, err = src.Transport.Get(ctx, id); err != nil {
					rc.Failed++
					st.Errors = append(st.Errors, fmt.Sprintf("%s %s: fetch: %v", rk, key, err))
					continue
				}
				if src.Name != DefaultSource {
					cm := *m
					cm.ID, cm.Source = src.Name+":"+m.ID, src.Name
					m = &cm
				}
				fetched[id] = m
			}
			if err := p.Handlers[r.Handler].Deliver(ctx, m); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				st.Errors = append(st.Errors, fmt.Sprintf("%s %s: %v", rk, key, err))
				if !IsRejected(err) {
					rc.Failed++
					continue
				}
				if err := p.State.Mark(rk, key, "rejected", p.now()); err != nil {
					return err
				}
				rc.Rejected++
				continue
			}
			if err := p.State.Mark(rk, key, "delivered", p.now()); err != nil {
				return err
			}
			rc.Delivered++
		}
	}
	return nil
}

// Runner runs polls one at a time in the background.
type Runner struct {
	p       *Poller
	timeout time.Duration

	mu           sync.Mutex
	running      bool
	adopting     bool
	startedAt    time.Time
	lastFinished time.Time
	last         *Stats
	lastErr      string
	lastAdopt    []string
}

// NewRunner returns a runner; each poll is cut off after timeout.
func NewRunner(p *Poller, timeout time.Duration) *Runner { return &Runner{p: p, timeout: timeout} }

// Status is a snapshot.
type Status struct {
	Running      bool
	Adopting     bool
	StartedAt    time.Time
	LastFinished time.Time
	Last         *Stats
	LastErr      string
	LastAdopt    []string // handlers the last poll adopted
	Seen         int
}

// Handlers lists the routes' handlers, in route order.
func (r *Runner) Handlers() []string {
	var out []string
	seen := map[string]bool{}
	for _, src := range r.p.sources() {
		for _, rt := range src.Routes {
			if !seen[rt.Handler] {
				seen[rt.Handler] = true
				out = append(out, rt.Handler)
			}
		}
	}
	return out
}

// Start begins a poll unless one is running, adopting the named
// handlers' routes (nil: deliver everything).
func (r *Runner) Start(adopt []string) bool {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return false
	}
	r.running, r.adopting, r.startedAt = true, len(adopt) > 0, time.Now()
	r.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
		defer cancel()
		started := time.Now()
		st, err := r.p.Poll(ctx, adopt)
		if _, perr := r.p.State.Prune(120*24*time.Hour, time.Now()); perr != nil && err == nil {
			err = perr
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.running, r.adopting = false, false
		r.lastFinished, r.last, r.lastAdopt = time.Now(), &st, adopt
		r.lastErr = ""
		if err != nil {
			r.lastErr = err.Error()
		}
		// Metadata only: counts, never message content.
		log.Printf("poll: done in %s adopt=%v listed=%d new=%d delivered=%d adopted=%d failed=%d rejected=%d capped=%t err=%v",
			time.Since(started).Round(time.Millisecond), adopt, st.Listed, st.New, st.Delivered, st.Adopted, st.Failed, st.Rejected, st.Capped, err)
	}()
	return true
}

// Status returns a snapshot.
func (r *Runner) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Status{Running: r.running, Adopting: r.adopting, StartedAt: r.startedAt, LastFinished: r.lastFinished,
		Last: r.last, LastErr: r.lastErr, LastAdopt: r.lastAdopt, Seen: r.p.State.Count()}
}
