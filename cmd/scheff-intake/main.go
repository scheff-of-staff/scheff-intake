// Command scheff-intake reads routed mail (Gmail, read-only) and hands
// each message to the package that owns it. See README.md.
//
//	scheff-intake            serve the poll API (configuration: env)
//	scheff-intake auth       one-time consent; prints the refresh token
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-intake/internal/gmail"
	"github.com/scheff-of-staff/scheff-intake/internal/handler"
	"github.com/scheff-of-staff/scheff-intake/internal/intake"
	"github.com/scheff-of-staff/scheff-intake/internal/route"
	"github.com/scheff-of-staff/scheff-intake/internal/source"
	"github.com/scheff-of-staff/scheff-intake/internal/state"
	"github.com/scheff-of-staff/scheff-intake/internal/web"
)

var version = "dev"

const defaultRoutes = "Scheff/Capture=capture:7d;Scheff/Research=research:14d;Scheff/Reading=newsletter:14d"

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "auth":
			os.Exit(runAuth(os.Args[2:]))
		case "check":
			os.Exit(runCheck())
		case "serve":
		case "version", "-version", "--version":
			fmt.Println(version)
			return
		default:
			fmt.Fprintf(os.Stderr, "usage: scheff-intake [serve|auth|check|version]\n")
			os.Exit(2)
		}
	}
	serve()
}

type validator interface{ Validate() error }

func serve() {
	log.Printf("scheff-intake %s", version)
	sources, err := loadSources(os.Getenv, os.ReadFile)
	if err != nil {
		log.Fatal(err)
	}
	for _, src := range sources {
		// Names and counts only: never addresses.
		log.Printf("source %s: %d routes, backfill=%t", src.Name, len(src.Routes), src.Backfill)
	}
	st, err := state.Open(env("INTAKE_STATE", "/data/state.json"))
	if err != nil {
		log.Fatal(err)
	}

	handlers := map[string]intake.Handler{}
	add := func(name, urlVar, tokenVar string, h interface {
		intake.Handler
		validator
	}) {
		if os.Getenv(urlVar) == "" {
			return
		}
		if err := h.Validate(); err != nil {
			log.Fatalf("%v (%s, %s)", err, urlVar, tokenVar)
		}
		handlers[name] = h
		log.Printf("handler %s on", name)
	}
	add("capture", "INTAKE_CAPTURE_URL", "INTAKE_CAPTURE_TOKEN",
		&handler.Capture{URL: os.Getenv("INTAKE_CAPTURE_URL"), Token: os.Getenv("INTAKE_CAPTURE_TOKEN")})
	add("research", "INTAKE_RESEARCH_URL", "INTAKE_RESEARCH_TOKEN",
		&handler.Research{URL: os.Getenv("INTAKE_RESEARCH_URL"), Token: os.Getenv("INTAKE_RESEARCH_TOKEN")})
	add("newsletter", "INTAKE_NEWSLETTER_URL", "INTAKE_NEWSLETTER_TOKEN",
		&handler.Newsletter{URL: os.Getenv("INTAKE_NEWSLETTER_URL"), Token: os.Getenv("INTAKE_NEWSLETTER_TOKEN")})

	p := &intake.Poller{Sources: sources, Handlers: handlers, State: st}
	if err := p.Validate(); err != nil {
		log.Fatalf("%v (set its INTAKE_*_URL and token, or drop the route)", err)
	}
	timeout, err := time.ParseDuration(env("INTAKE_POLL_TIMEOUT", "15m"))
	if err != nil || timeout <= 0 {
		log.Fatal("INTAKE_POLL_TIMEOUT must be a positive duration, e.g. 15m")
	}
	h, err := web.New(web.Config{Token: os.Getenv("INTAKE_API_TOKEN"), Runner: intake.NewRunner(p, timeout)})
	if err != nil {
		log.Fatal(err)
	}

	addr := env("INTAKE_LISTEN", "127.0.0.1:8447")
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		log.Printf("scheff-intake listening on %s (%d sources)", addr, len(sources))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

// expandHome expands a leading "~/", which a shell leaves alone inside
// quotes (as in make auth CLIENT="~/Downloads/…").
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// runAuth is the one-time consent, run on a machine with a browser. The
// refresh token is the only thing written to stdout.
func runAuth(args []string) int {
	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	clientFile := fs.String("client", "", "the client JSON downloaded from Google Cloud Console (Desktop app)")
	listen := fs.String("listen", "", "address for Google's redirect (default a random 127.0.0.1 port; in Docker use 0.0.0.0:8765 with -p 127.0.0.1:8765:8765)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	id, secret := os.Getenv("INTAKE_GMAIL_CLIENT_ID"), os.Getenv("INTAKE_GMAIL_CLIENT_SECRET")
	if *clientFile != "" {
		raw, err := os.ReadFile(expandHome(*clientFile))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if id, secret, err = gmail.ParseClientFile(raw); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if id == "" || secret == "" {
		fmt.Fprintln(os.Stderr, "auth: pass -client <client JSON> or set INTAKE_GMAIL_CLIENT_ID and INTAKE_GMAIL_CLIENT_SECRET")
		return 2
	}
	c := &gmail.Consent{ClientID: id, ClientSecret: secret, Listen: *listen, OnURL: func(u string) {
		fmt.Fprintf(os.Stderr, "Open this URL in a browser on this machine, sign in, and allow read-only Gmail access:\n\n%s\n\nWaiting (5 minutes)…\n", u)
	}}
	rt, err := c.Run(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	gm := &gmail.Client{ClientID: id, ClientSecret: secret, RefreshToken: rt}
	if _, err := gm.List(context.Background(), "in:inbox newer_than:1d"); err != nil {
		fmt.Fprintf(os.Stderr, "the token was issued but a test read failed: %v\n", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "Consent OK (gmail.readonly; a test read worked). The refresh token is on stdout; store it as a secret, never in a file in the repo.")
	fmt.Println(rt)
	return 0
}

// loadSources builds the sources to poll: from the sources file named by
// INTAKE_SOURCES_FILE, or, without one, the single default mailbox from
// INTAKE_GMAIL_REFRESH_TOKEN and INTAKE_ROUTES (as before sources
// existed). Every Gmail source shares the OAuth client in
// INTAKE_GMAIL_CLIENT_ID / _CLIENT_SECRET. Errors name sources and
// variables, never addresses or secret values.
func loadSources(getenv func(string) string, readFile func(string) ([]byte, error)) ([]intake.Source, error) {
	id, secret := getenv("INTAKE_GMAIL_CLIENT_ID"), getenv("INTAKE_GMAIL_CLIENT_SECRET")
	path := getenv("INTAKE_SOURCES_FILE")
	if path == "" {
		spec := getenv("INTAKE_ROUTES")
		if spec == "" {
			spec = defaultRoutes
		}
		routes, err := route.Parse(spec)
		if err != nil {
			return nil, err
		}
		gm := &gmail.Client{ClientID: id, ClientSecret: secret, RefreshToken: getenv("INTAKE_GMAIL_REFRESH_TOKEN")}
		if err := gm.Validate(); err != nil {
			return nil, err
		}
		return []intake.Source{{Name: intake.DefaultSource, Transport: gm, Routes: routes, Backfill: true}}, nil
	}
	raw, err := readFile(path)
	if err != nil {
		return nil, errors.New("INTAKE_SOURCES_FILE: can't read the sources file")
	}
	specs, err := source.Parse(raw)
	if err != nil {
		return nil, err
	}
	out := make([]intake.Source, 0, len(specs))
	for _, sp := range specs {
		gm := &gmail.Client{ClientID: id, ClientSecret: secret, RefreshToken: getenv(sp.RefreshTokenEnv)}
		if gm.RefreshToken == "" {
			return nil, fmt.Errorf("source %s: %s is empty (run auth for that mailbox and set it)", sp.Name, sp.RefreshTokenEnv)
		}
		if err := gm.Validate(); err != nil {
			return nil, fmt.Errorf("source %s: %v", sp.Name, err)
		}
		out = append(out, intake.Source{Name: sp.Name, Transport: gm, Routes: sp.Routes, Backfill: sp.Backfill})
	}
	return out, nil
}

// runCheck runs every route's search once and prints what it finds
// (counts only), without fetching, delivering or recording anything.
// Run it where intake runs, with the same environment (in a Scheff
// deployment: make intake-check). Exits 1 if any route's search failed.
func runCheck() int {
	sources, err := loadSources(os.Getenv, os.ReadFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	st, err := state.Open(env("INTAKE_STATE", "/data/state.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rows := (&intake.Poller{Sources: sources, State: st}).Check(ctx)
	fmt.Print(intake.FormatCheck(rows))
	for _, r := range rows {
		if r.Err != "" {
			return 1
		}
	}
	return 0
}
