package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	for in, want := range map[string]string{
		"~/Downloads/c.json": filepath.Join(home, "Downloads/c.json"),
		"/abs/c.json":        "/abs/c.json",
		"rel/c.json":         "rel/c.json",
		"~other/c.json":      "~other/c.json",
	} {
		if got := expandHome(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}
