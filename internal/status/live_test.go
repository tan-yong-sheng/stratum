package status

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/config"
)

// liveFixture is status's fixture plus an origin adapter script, so originFor
// has something to resolve.
func liveFixture(t *testing.T) string {
	t.Helper()
	dir := fixture(t)
	write(t, filepath.Join(dir, "origins", "instabox", "origin.sh"), "#!/bin/sh\nexit 0\n")
	write(t, filepath.Join(dir, "auth.json"), `{"secrets":{"github-token":"x"},"origins":{"work":{"api_key":"k"}}}`)
	return dir
}

func TestOriginForBuildsAdapterEnv(t *testing.T) {
	dir := liveFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := d.Config.Machines["box"]
	script, env, _, err := originFor(d, m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(script, filepath.Join("origins", "instabox", "origin.sh")) {
		t.Errorf("script = %q, want the instabox adapter", script)
	}
	// The origin type upper-cases into the env prefix, and the credential
	// key is present. The VALUE is never asserted here beyond presence.
	if env["INSTABOX_API_KEY"] != "k" {
		t.Errorf("INSTABOX_API_KEY = %q, want the auth.json value", env["INSTABOX_API_KEY"])
	}
}

func TestLiveSkipsSshMachine(t *testing.T) {
	dir := liveFixture(t)
	// Give box an address instead of an origin: live must not probe it.
	path := filepath.Join(dir, "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), `origin = "work"`, `address = "me@host"`, 1))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Live(d, "box")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.Machines[0].Notes, "\n")
	if !strings.Contains(joined, "skipped") {
		t.Errorf("live report does not say the ssh machine was skipped: %q", joined)
	}
	if len(r.Problems) != 0 {
		t.Errorf("problems = %v, want none for a skipped machine", r.Problems)
	}
}

func TestLiveReportsUnreachableOrigin(t *testing.T) {
	dir := liveFixture(t)
	// An adapter that always fails makes the machine unreachable.
	write(t, filepath.Join(dir, "origins", "instabox", "origin.sh"), "#!/bin/sh\nexit 2\n")
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Live(d, "box")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range r.Problems {
		if strings.Contains(p, "unreachable") {
			found = true
		}
	}
	if !found {
		t.Errorf("problems = %v, want an unreachable report", r.Problems)
	}
	if r.Machines[0].State != StateFailed {
		t.Errorf("state = %q, want fail", r.Machines[0].State)
	}
	if !strings.Contains(r.Summary, "1 fail") {
		t.Errorf("summary = %q, want the failed machine counted", r.Summary)
	}
	if !strings.Contains(r.Next, "connectivity") {
		t.Errorf("next = %q, want a connectivity hint", r.Next)
	}
}
