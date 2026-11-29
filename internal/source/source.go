// Package source reads the sources file: the mailboxes (later other
// channels) intake reads, each with its own credentials and routes.
// Secrets never appear in the file; it names the environment variables
// that hold them, and only variables starting with INTAKE_ are allowed,
// so a sources file can't point intake at other secrets in its
// environment.
//
// Errors describe what's wrong without repeating addresses.
package source

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/route"
)

const (
	defaultWindow = 14 * 24 * time.Hour
	maxWindowDays = 90
	maxSources    = 20
	maxRoutes     = 20
)

var (
	nameRe    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	handlerRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	labelRe   = regexp.MustCompile(`^[A-Za-z0-9 _./+-]{1,100}$`)
	envRe     = regexp.MustCompile(`^INTAKE_[A-Z0-9_]{1,64}$`)
	windowRe  = regexp.MustCompile(`^([0-9]{1,3})d$`)
	tagRe     = regexp.MustCompile(`^\+[a-z0-9][a-z0-9._-]{0,31}$`)
	// A deliberately plain address shape: one @, no spaces or quotes.
	addressRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
)

// Source is one place intake reads from.
type Source struct {
	Name            string
	Transport       string // "gmail"
	Address         string // the mailbox's address; needed for "+tag" routes
	RefreshTokenEnv string
	ReplyVia        string // the delivery sender account (channels C2); unused by intake
	Backfill        bool   // deliver the window on the first poll instead of starting from now
	Routes          []route.Route
}

type fileRoute struct {
	Label   string `json:"label"`
	To      string `json:"to"`
	Handler string `json:"handler"`
	Window  string `json:"window"`
}

type fileSource struct {
	Name            string      `json:"name"`
	Transport       string      `json:"transport"`
	Address         string      `json:"address"`
	RefreshTokenEnv string      `json:"refresh_token_env"`
	ReplyVia        string      `json:"reply_via"`
	Backfill        bool        `json:"backfill"`
	Routes          []fileRoute `json:"routes"`
}

type file struct {
	Sources []fileSource `json:"sources"`
}

// Parse reads and validates a sources file.
func Parse(raw []byte) ([]Source, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f file
	if err := dec.Decode(&f); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return nil, fmt.Errorf("sources file: not valid JSON (byte %d)", syn.Offset)
		}
		if strings.Contains(err.Error(), "unknown field") {
			// The message names the field, which is safe and useful.
			return nil, fmt.Errorf("sources file: %v", err)
		}
		return nil, errors.New("sources file: not the expected shape")
	}
	if len(f.Sources) == 0 {
		return nil, errors.New("sources file: no sources")
	}
	if len(f.Sources) > maxSources {
		return nil, fmt.Errorf("sources file: at most %d sources", maxSources)
	}
	seen := map[string]bool{}
	out := make([]Source, 0, len(f.Sources))
	for i, fs := range f.Sources {
		s, err := fs.build()
		if err != nil {
			return nil, fmt.Errorf("sources file: source %d: %w", i+1, err)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("sources file: source name %q is used twice", s.Name)
		}
		seen[s.Name] = true
		out = append(out, s)
	}
	return out, nil
}

func (fs fileSource) build() (Source, error) {
	s := Source{Name: fs.Name, Transport: fs.Transport, Address: fs.Address,
		RefreshTokenEnv: fs.RefreshTokenEnv, ReplyVia: fs.ReplyVia, Backfill: fs.Backfill}
	switch {
	case !nameRe.MatchString(s.Name):
		return s, errors.New("name must be lowercase letters, digits and dashes (up to 32)")
	case s.Transport != "gmail":
		return s, fmt.Errorf("%s: transport must be \"gmail\"", s.Name)
	case !envRe.MatchString(s.RefreshTokenEnv):
		return s, fmt.Errorf("%s: refresh_token_env must name a variable starting with INTAKE_", s.Name)
	case s.Address != "" && !addressRe.MatchString(s.Address):
		return s, fmt.Errorf("%s: address doesn't look like an email address", s.Name)
	case s.ReplyVia != "" && !nameRe.MatchString(s.ReplyVia):
		return s, fmt.Errorf("%s: reply_via must be a sender account name", s.Name)
	case len(fs.Routes) == 0:
		return s, fmt.Errorf("%s: no routes", s.Name)
	case len(fs.Routes) > maxRoutes:
		return s, fmt.Errorf("%s: at most %d routes", s.Name, maxRoutes)
	}
	seen := map[string]bool{}
	for j, fr := range fs.Routes {
		r, err := fr.build(s.Address)
		if err != nil {
			return s, fmt.Errorf("%s: route %d: %w", s.Name, j+1, err)
		}
		key := r.Label + "\x00" + r.To + "\x00" + r.Handler
		if seen[key] {
			return s, fmt.Errorf("%s: route %d repeats an earlier route", s.Name, j+1)
		}
		seen[key] = true
		s.Routes = append(s.Routes, r)
	}
	return s, nil
}

func (fr fileRoute) build(address string) (route.Route, error) {
	r := route.Route{Handler: fr.Handler, Window: defaultWindow}
	switch {
	case fr.Label != "" && fr.To != "":
		return r, errors.New("give either label or to, not both")
	case fr.Label != "":
		if !labelRe.MatchString(fr.Label) {
			return r, errors.New("label has characters Gmail search can't take")
		}
		r.Label = fr.Label
	case strings.HasPrefix(fr.To, "+"):
		if !tagRe.MatchString(fr.To) {
			return r, errors.New("a +tag is lowercase letters, digits, dots, dashes or underscores")
		}
		if address == "" {
			return r, errors.New("a +tag route needs the source's address")
		}
		local, domain, _ := strings.Cut(address, "@")
		r.To = local + fr.To + "@" + domain
	case fr.To != "":
		if !addressRe.MatchString(fr.To) {
			return r, errors.New("to doesn't look like an email address")
		}
		r.To = fr.To
	default:
		return r, errors.New("give a label or a to address")
	}
	if !handlerRe.MatchString(fr.Handler) {
		return r, errors.New("handler must be a lowercase name")
	}
	if fr.Window != "" {
		m := windowRe.FindStringSubmatch(fr.Window)
		if m == nil {
			return r, errors.New("window must look like 7d")
		}
		days, _ := strconv.Atoi(m[1])
		if days < 1 || days > maxWindowDays {
			return r, fmt.Errorf("window must be 1–%d days", maxWindowDays)
		}
		r.Window = time.Duration(days) * 24 * time.Hour
	}
	return r, nil
}
