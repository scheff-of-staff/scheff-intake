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
		case "serve":
		case "version", "-version", "--version":
			fmt.Println(version)
			return
		default:
			fmt.Fprintf(os.Stderr, "usage: scheff-intake [serve|auth|version]\n")
			os.Exit(2)
		}
	}
	serve()
}

type validator interface{ Validate() error }

func serve() {
	log.Printf("scheff-intake %s", version)
	routes, err := route.Parse(env("INTAKE_ROUTES", defaultRoutes))
	if err != nil {
		log.Fatal(err)
	}
	st, err := state.Open(env("INTAKE_STATE", "/data/state.json"))
	if err != nil {
		log.Fatal(err)
	}
	gm := &gmail.Client{ClientID: os.Getenv("INTAKE_GMAIL_CLIENT_ID"), ClientSecret: os.Getenv("INTAKE_GMAIL_CLIENT_SECRET"),
		RefreshToken: os.Getenv("INTAKE_GMAIL_REFRESH_TOKEN")}
	if err := gm.Validate(); err != nil {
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

	p := &intake.Poller{Routes: routes, Transport: gm, Handlers: handlers, State: st}
	if err := p.Validate(); err != nil {
		log.Fatalf("%v (set its INTAKE_*_URL and token, or drop the route from INTAKE_ROUTES)", err)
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
		log.Printf("scheff-intake listening on %s (%d routes)", addr, len(routes))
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
	c := &gmail.Consent{ClientID: id, ClientSecret: secret, OnURL: func(u string) {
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
