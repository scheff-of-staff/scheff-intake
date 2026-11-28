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

// Poller runs one pass over every route.
type Poller struct {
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
	Label     string `json:"label"`
	Handler   string `json:"handler"`
	Listed    int    `json:"listed"`
	New       int    `json:"new"`
	Delivered int    `json:"delivered"`
	Adopted   int    `json:"adopted"`
	Failed    int    `json:"failed"`
	Rejected  int    `json:"rejected"`
	Capped    bool   `json:"capped"`
}

// Validate checks the wiring before the first poll.
func (p *Poller) Validate() error {
	if p.Transport == nil {
		return errors.New("intake: no transport configured")
	}
	if p.State == nil {
		return errors.New("intake: no state store")
	}
	for _, r := range p.Routes {
		if p.Handlers[r.Handler] == nil {
			return fmt.Errorf("intake: route %q names unknown handler %q", r.Label, r.Handler)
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
	fetched := map[string]*message.Message{}
	work := 0
	for _, r := range p.Routes {
		st.Routes++
		st.ByRoute = append(st.ByRoute, RouteStats{Label: r.Label, Handler: r.Handler})
		rc := &st.ByRoute[len(st.ByRoute)-1]
		if err := ctx.Err(); err != nil {
			return st, err
		}
		ids, err := p.Transport.List(ctx, r.Query())
		if err != nil {
			if ctx.Err() != nil {
				return st, ctx.Err()
			}
			rc.Failed++
			st.Errors = append(st.Errors, fmt.Sprintf("%s: list: %v", r.Handler, err))
			continue
		}
		rc.Listed += len(ids)
		for _, id := range ids {
			key := p.Transport.Name() + ":" + id
			if p.State.Seen(r.Handler, key) {
				continue
			}
			if work >= limit {
				st.Capped, rc.Capped = true, true
				break
			}
			work++
			rc.New++
			if err := ctx.Err(); err != nil {
				return st, err
			}
			if adopting[r.Handler] {
				if err := p.State.Mark(r.Handler, key, "adopted", p.now()); err != nil {
					return st, err
				}
				rc.Adopted++
				continue
			}
			m, ok := fetched[id]
			if !ok {
				if m, err = p.Transport.Get(ctx, id); err != nil {
					rc.Failed++
					st.Errors = append(st.Errors, fmt.Sprintf("%s %s: fetch: %v", r.Handler, key, err))
					continue
				}
				fetched[id] = m
			}
			if err := p.Handlers[r.Handler].Deliver(ctx, m); err != nil {
				if ctx.Err() != nil {
					return st, ctx.Err()
				}
				st.Errors = append(st.Errors, fmt.Sprintf("%s %s: %v", r.Handler, key, err))
				if !IsRejected(err) {
					rc.Failed++
					continue
				}
				if err := p.State.Mark(r.Handler, key, "rejected", p.now()); err != nil {
					return st, err
				}
				rc.Rejected++
				continue
			}
			if err := p.State.Mark(r.Handler, key, "delivered", p.now()); err != nil {
				return st, err
			}
			rc.Delivered++
		}
	}
	return st, nil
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
	for _, rt := range r.p.Routes {
		if !seen[rt.Handler] {
			seen[rt.Handler] = true
			out = append(out, rt.Handler)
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
