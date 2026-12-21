package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func testEnv(home string) (*Env, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	return &Env{
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errb,
		Getenv: func(k string) string {
			if k == "SQUAD_HOME" {
				return home
			}
			return ""
		},
		UserHome:     func() (string, error) { return "/nonexistent", nil },
		IsTerminal:   func() bool { return false },
		ReadPassword: func(string) (string, error) { return "", nil },
	}, &out, &errb
}

func TestHelpAndUsageCodes(t *testing.T) {
	e, out, errb := testEnv("/tmp/x")
	if c := Run(context.Background(), []string{"--help"}, e); c != 0 || !strings.Contains(out.String(), "sweep") {
		t.Fatalf("help: code %d out %q", c, out.String())
	}
	if c := Run(context.Background(), nil, e); c != 2 || !strings.Contains(errb.String(), "Usage") {
		t.Fatalf("no args: code %d", c)
	}
	errb.Reset()
	if c := Run(context.Background(), []string{"frobnicate"}, e); c != 2 || !strings.Contains(errb.String(), `unknown command "frobnicate"`) {
		t.Fatalf("unknown: code %d err %q", c, errb.String())
	}
}

func TestVersion(t *testing.T) {
	e, out, _ := testEnv("/tmp/x")
	if c := Run(context.Background(), []string{"version"}, e); c != 0 || strings.TrimSpace(out.String()) != "squad "+Version {
		t.Fatalf("code %d out %q", c, out.String())
	}
	if c := Run(context.Background(), []string{"version", "extra"}, e); c != 2 {
		t.Fatalf("extra arg should be a usage error, got %d", c)
	}
}

func TestEveryDocumentedCommandIsRegistered(t *testing.T) {
	for _, n := range []string{"init", "sweep", "status", "hub", "user", "config", "version"} {
		if _, ok := commands()[n]; !ok {
			t.Errorf("missing command %s", n)
		}
	}
}

func TestPathsFromEnv(t *testing.T) {
	e, _, _ := testEnv("/srv/s")
	p, err := e.Paths()
	if err != nil || p.Root != "/srv/s" {
		t.Fatalf("%v %v", p.Root, err)
	}
}
