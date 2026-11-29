package route

import (
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	rs, err := Parse(" Scheff/Capture = capture : 7d ; Scheff/Reading=newsletter:14d;Scheff/Research=research ")
	if err != nil {
		t.Fatal(err)
	}
	want := []Route{
		{Label: "Scheff/Capture", Handler: "capture", Window: 7 * 24 * time.Hour},
		{Label: "Scheff/Reading", Handler: "newsletter", Window: 14 * 24 * time.Hour},
		{Label: "Scheff/Research", Handler: "research", Window: DefaultWindow},
	}
	if len(rs) != len(want) {
		t.Fatalf("routes = %+v", rs)
	}
	for i := range want {
		if rs[i] != want[i] {
			t.Errorf("route %d = %+v, want %+v", i, rs[i], want[i])
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, in := range []string{
		"", "Scheff/Capture", "=capture", "Scheff/Capture=", "Scheff/Capture=Capture!",
		"Scheff/Capture=capture:7", "Scheff/Capture=capture:0d", "Scheff/Capture=capture:400d",
		"Scheff/Capture=capture;Scheff/Capture=research", `Scheff "x"=capture`,
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestQuery(t *testing.T) {
	r := Route{Label: "Scheff/Capture", Handler: "capture", Window: 7 * 24 * time.Hour}
	// The form the n8n workflows used for years: unquoted, as Gmail's own
	// search box writes it.
	if q := r.Query(); q != `label:Scheff/Capture newer_than:7d` {
		t.Fatalf("query = %q", q)
	}
}

func TestQuerySpaces(t *testing.T) {
	routes, err := Parse("My Label/Sub Thing=capture:3d")
	if err != nil {
		t.Fatal(err)
	}
	// Gmail writes spaces in label names as "-" in search.
	if q := routes[0].Query(); q != "label:My-Label/Sub-Thing newer_than:3d" {
		t.Fatalf("query %q", q)
	}
}

func TestQueryForRecipientAddress(t *testing.T) {
	r := Route{To: "assistant+capture@example.org", Handler: "capture", Window: 3 * 24 * time.Hour}
	// Any of To, Cc or Delivered-To: mail an account sends to its own
	// address (no Delivered-To header) must match, and so must forwarded
	// or Bcc'd mail (Delivered-To only).
	if q := r.Query(); q != "{to:assistant+capture@example.org cc:assistant+capture@example.org deliveredto:assistant+capture@example.org} newer_than:3d" {
		t.Fatalf("query = %q", q)
	}
}
