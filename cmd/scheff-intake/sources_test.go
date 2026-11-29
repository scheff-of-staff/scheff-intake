package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-intake/internal/intake"
)

func fakeEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSourcesLegacyEnv(t *testing.T) {
	ss, err := loadSources(fakeEnv(map[string]string{
		"INTAKE_GMAIL_CLIENT_ID": "id", "INTAKE_GMAIL_CLIENT_SECRET": "s", "INTAKE_GMAIL_REFRESH_TOKEN": "rt",
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 1 || ss[0].Name != intake.DefaultSource || !ss[0].Backfill || len(ss[0].Routes) != 3 {
		t.Fatalf("sources = %+v", ss)
	}
}

const twoSourcesFile = `{"sources":[
 {"name":"default","transport":"gmail","refresh_token_env":"INTAKE_GMAIL_REFRESH_TOKEN",
  "routes":[{"label":"Scheff/Capture","handler":"capture","window":"7d"}]},
 {"name":"side","transport":"gmail","address":"assistant@example.org","refresh_token_env":"INTAKE_SIDE_TOKEN",
  "routes":[{"to":"+research","handler":"research"}]}]}`

func TestSourcesFromFile(t *testing.T) {
	env := map[string]string{
		"INTAKE_GMAIL_CLIENT_ID": "id", "INTAKE_GMAIL_CLIENT_SECRET": "s",
		"INTAKE_GMAIL_REFRESH_TOKEN": "rt1", "INTAKE_SIDE_TOKEN": "rt2",
		"INTAKE_SOURCES_FILE": "/run/sources.json",
	}
	read := func(p string) ([]byte, error) {
		if p != "/run/sources.json" {
			return nil, errors.New("wrong path")
		}
		return []byte(twoSourcesFile), nil
	}
	ss, err := loadSources(fakeEnv(env), read)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Name != "default" || ss[1].Name != "side" || ss[1].Backfill {
		t.Fatalf("sources = %+v", ss)
	}
	if ss[1].Routes[0].To != "assistant+research@example.org" {
		t.Fatalf("side route = %+v", ss[1].Routes[0])
	}
}

func TestSourcesFileRefusals(t *testing.T) {
	base := map[string]string{"INTAKE_GMAIL_CLIENT_ID": "id", "INTAKE_GMAIL_CLIENT_SECRET": "s",
		"INTAKE_GMAIL_REFRESH_TOKEN": "rt1", "INTAKE_SIDE_TOKEN": "rt2", "INTAKE_SOURCES_FILE": "/f"}
	ok := func(string) ([]byte, error) { return []byte(twoSourcesFile), nil }
	cases := map[string]struct {
		drop string
		read func(string) ([]byte, error)
	}{
		"missing token":   {"INTAKE_SIDE_TOKEN", ok},
		"missing client":  {"INTAKE_GMAIL_CLIENT_ID", ok},
		"unreadable file": {"", func(string) ([]byte, error) { return nil, errors.New("nope") }},
		"bad file":        {"", func(string) ([]byte, error) { return []byte("{"), nil }},
	}
	for name, c := range cases {
		env := map[string]string{}
		for k, v := range base {
			if k != c.drop {
				env[k] = v
			}
		}
		_, err := loadSources(fakeEnv(env), c.read)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "rt2") || strings.Contains(err.Error(), "assistant@") {
			t.Errorf("%s: error leaks a secret or address: %v", name, err)
		}
	}
}
