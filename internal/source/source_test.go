package source

import (
	"strings"
	"testing"
	"time"
)

const good = `{
  "sources": [
    {"name": "personal", "transport": "gmail", "refresh_token_env": "INTAKE_PERSONAL_GMAIL_REFRESH_TOKEN",
     "routes": [{"label": "Scheff/Capture", "handler": "capture", "window": "7d"},
                {"label": "Scheff/Reading", "handler": "newsletter"}]},
    {"name": "side-gig", "transport": "gmail", "address": "assistant@example.org",
     "refresh_token_env": "INTAKE_SIDEGIG_TOKEN", "reply_via": "sender-a", "backfill": true,
     "routes": [{"to": "+capture", "handler": "capture", "window": "3d"},
                {"to": "requests@example.org", "handler": "research"}]}
  ]
}`

func TestParse(t *testing.T) {
	ss, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Name != "personal" || ss[1].Name != "side-gig" || !ss[1].Backfill || ss[1].ReplyVia != "sender-a" {
		t.Fatalf("sources = %+v", ss)
	}
	p := ss[0]
	if p.RefreshTokenEnv != "INTAKE_PERSONAL_GMAIL_REFRESH_TOKEN" || len(p.Routes) != 2 {
		t.Fatalf("personal = %+v", p)
	}
	if p.Routes[0].Label != "Scheff/Capture" || p.Routes[0].Window != 7*24*time.Hour || p.Routes[1].Window != 14*24*time.Hour {
		t.Fatalf("personal routes = %+v", p.Routes)
	}
	s := ss[1]
	if s.Routes[0].To != "assistant+capture@example.org" || s.Routes[0].Label != "" || s.Routes[1].To != "requests@example.org" {
		t.Fatalf("side-gig routes = %+v", s.Routes)
	}
}

func TestParseRefusals(t *testing.T) {
	src := func(body string) string { return `{"sources":[` + body + `]}` }
	ok := `{"name":"a","transport":"gmail","refresh_token_env":"INTAKE_A","routes":[{"label":"L","handler":"capture"}]}`
	cases := map[string]string{
		"not json":             `{`,
		"no sources":           `{"sources":[]}`,
		"unknown field":        src(`{"name":"a","transport":"gmail","refresh_token_env":"INTAKE_A","password":"x","routes":[{"label":"L","handler":"capture"}]}`),
		"bad name":             src(strings.Replace(ok, `"name":"a"`, `"name":"A b"`, 1)),
		"duplicate name":       src(ok + "," + ok),
		"unknown transport":    src(strings.Replace(ok, `"gmail"`, `"pigeon"`, 1)),
		"no token env":         src(strings.Replace(ok, `"refresh_token_env":"INTAKE_A",`, "", 1)),
		"token env not ours":   src(strings.Replace(ok, `INTAKE_A`, `LITELLM_MASTER_KEY`, 1)),
		"no routes":            src(`{"name":"a","transport":"gmail","refresh_token_env":"INTAKE_A","routes":[]}`),
		"label and to":         src(strings.Replace(ok, `"label":"L"`, `"label":"L","to":"x@example.org"`, 1)),
		"neither label nor to": src(strings.Replace(ok, `"label":"L",`, ``, 1)),
		"plus tag no address":  src(strings.Replace(ok, `"label":"L"`, `"to":"+capture"`, 1)),
		"bad address":          src(strings.Replace(ok, `"label":"L"`, `"to":"not an address"`, 1)),
		"bad handler":          src(strings.Replace(ok, `"capture"`, `"Capture!"`, 1)),
		"window too long":      src(strings.Replace(ok, `"handler":"capture"`, `"handler":"capture","window":"91d"`, 1)),
		"duplicate route":      src(`{"name":"a","transport":"gmail","refresh_token_env":"INTAKE_A","routes":[{"label":"L","handler":"capture"},{"label":"L","handler":"capture"}]}`),
	}
	for name, body := range cases {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseErrorsDontEchoAddresses(t *testing.T) {
	_, err := Parse([]byte(`{"sources":[{"name":"a","transport":"gmail","refresh_token_env":"INTAKE_A","routes":[{"to":"secret.person@@example.org","handler":"capture"}]}]}`))
	if err == nil || strings.Contains(err.Error(), "secret.person") {
		t.Fatalf("err = %v", err)
	}
}
