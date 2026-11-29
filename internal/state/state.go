// Package state remembers which messages intake has handled, per route,
// so each is delivered once. It is intake's own file (not the vault).
// A corrupt file is an error rather than an empty store: starting empty
// would re-deliver every message still in the transport's window.
package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type entry struct {
	Outcome string    `json:"outcome"` // delivered | adopted | rejected
	At      time.Time `json:"at"`
}

type file struct {
	Version int                         `json:"version"`
	Seen    map[string]map[string]entry `json:"seen"` // route → message key → entry
}

// Store is the processed-message record.
type Store struct {
	path string
	mu   sync.Mutex
	f    file
}

// Open loads the store, creating its directory; a missing file is empty.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: path, f: file{Version: 1, Seen: map[string]map[string]entry{}}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.f); err != nil {
		return nil, errors.New("state file is unreadable; fix or remove it deliberately (removing it re-delivers every message in the window)")
	}
	if s.f.Seen == nil {
		s.f.Seen = map[string]map[string]entry{}
	}
	return s, nil
}

// StartMarker is recorded on a route the first time a new source is
// polled, so "start from now" happens once even if the window was empty.
// Prune never removes it.
const StartMarker = "_started"

// Has reports whether anything was ever recorded on route.
func (s *Store) Has(route string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.f.Seen[route]
	return ok
}

// Seen reports whether key was handled on route.
func (s *Store) Seen(route, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.f.Seen[route][key]
	return ok
}

// Mark records key as handled on route and saves.
func (s *Store) Mark(route, key, outcome string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f.Seen[route] == nil {
		s.f.Seen[route] = map[string]entry{}
	}
	s.f.Seen[route][key] = entry{Outcome: outcome, At: at.UTC()}
	return s.save()
}

// Prune drops entries older than maxAge (beyond every route's window).
func (s *Store) Prune(maxAge time.Duration, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for route, m := range s.f.Seen {
		for k, e := range m {
			if k == StartMarker {
				continue // kept for good: losing it would re-adopt the route's window
			}
			if now.Sub(e.At) > maxAge {
				delete(m, k)
				n++
			}
		}
		if len(m) == 0 {
			delete(s.f.Seen, route)
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, s.save()
}

// Count is the number of recorded entries.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.f.Seen {
		n += len(m)
	}
	return n
}

func (s *Store) save() error {
	b, err := json.MarshalIndent(s.f, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
