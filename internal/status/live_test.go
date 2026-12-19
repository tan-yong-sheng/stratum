package status

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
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

// TestProbeMachineSendsTheLoginEvalArgv proves probeMachine hands a
// shell-parsed origin the issue #109 login-shell argv: eval plus the
// program that unsets the loader variables and execs `bash -l -c`. A
// regression in the originType threading would send a plain argv and fail
// this test.
func TestProbeMachineSendsTheLoginEvalArgv(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	t.Setenv("ARGV_LOG", log)
	write(t, filepath.Join(dir, "origins", "fake", "origin.sh"),
		"#!/usr/bin/env bash\ncase \"$1\" in\n"+
			"  exec) printf '\\037' >> \"$ARGV_LOG\"\n"+
			"    for a in \"$@\"; do printf '%s\\036' \"$a\" >> \"$ARGV_LOG\"; done\n"+
			"    exit 0 ;;\n"+
			"esac\nexit 0\n")
	write(t, filepath.Join(dir, "auth.json"), `{"origins":{}}`)
	origin := "work"
	d := &config.Doc{
		Dir: dir,
		Config: &config.Config{
			Origins:  map[string]config.Origin{"work": {Type: "fake"}},
			Machines: map[string]config.Machine{"box": {Origin: &origin, Components: []string{"t3"}}},
		},
		Origins: map[string]*config.OriginPlugin{
			"fake": {Name: "fake", Verbs: []string{"exists", "exec", "push"}},
		},
		Components: map[string]*config.Component{
			"t3": {Name: "t3", Kind: config.KindInstall, Probe: "probe-cmd-xyz"},
		},
	}
	probes, err := probeMachine(d, "box", d.Config.Machines["box"])
	if err != nil {
		t.Fatal(err)
	}
	if len(probes) != 2 || !probes[0].OK {
		t.Fatalf("probes = %+v, want the component probe and the browser sandbox probe", probes)
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("fake origin recorded nothing: %v", err)
	}
	var calls [][]string
	for _, rec := range strings.Split(string(data), "\037") {
		fields := strings.Split(rec, "\036")
		if n := len(fields); n > 0 && fields[n-1] == "" {
			fields = fields[:n-1]
		}
		if len(fields) > 0 && fields[0] != "" {
			calls = append(calls, fields)
		}
	}
	if len(calls) != 3 {
		t.Fatalf("exec calls = %q, want the reachability check and one per probe", calls)
	}
	wantReach := []string{"exec", "box", "--", "true"}
	if !reflect.DeepEqual(calls[0], wantReach) {
		t.Fatalf("reachability argv = %q, want %q", calls[0], wantReach)
	}
	wantProbe := append([]string{"exec", "box", "--"}, remoteexec.LoginArgv("fake", "probe-cmd-xyz")...)
	if !reflect.DeepEqual(calls[1], wantProbe) {
		t.Fatalf("probe argv = %q, want %q", calls[1], wantProbe)
	}
	prog := calls[1][len(calls[1])-1]
	if !strings.Contains(prog, "command exec 'bash' '-l' '-c'") {
		t.Fatalf("probe program does not exec the login shell: %q", prog)
	}
}
