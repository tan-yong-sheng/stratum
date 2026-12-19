package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/clientcheck"
	"github.com/tan-yong-sheng/stratum/internal/config"
)

// preflightBin puts a fake binary on PATH for the test.
func preflightBin(t *testing.T, name, versionOut string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n"
	if versionOut != "" {
		script += "if [ \"$1\" = \"--version\" ]; then echo '" + versionOut + "'; exit 0; fi\n"
	}
	script += "exit 0\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("PATH")
	os.Setenv("PATH", dir+string(os.PathListSeparator)+old)
	t.Cleanup(func() { os.Setenv("PATH", old) })
}

func TestCheckClientPreflightBlocksOnAMissingBinary(t *testing.T) {
	err := checkClientPreflight(&config.ClientPlugin{Preflight: []config.ClientPreflight{
		{ID: "cli", Kind: "binary", Bin: "definitely-not-a-real-binary-xyz"},
	}})
	if err == nil {
		t.Fatal("a missing binary must stop the link")
	}
	if !strings.Contains(err.Error(), "cli") {
		t.Errorf("error = %q, want it to name the failing check", err)
	}
}

func TestCheckClientPreflightPassesWhenTheBinaryIsThere(t *testing.T) {
	preflightBin(t, "fakebin-link", "")
	if err := checkClientPreflight(&config.ClientPlugin{Preflight: []config.ClientPreflight{
		{ID: "cli", Kind: "binary", Bin: "fakebin-link"},
	}}); err != nil {
		t.Fatalf("checkClientPreflight = %v, want nil", err)
	}
}

func TestCheckClientPreflightWarningDoesNotStopTheLink(t *testing.T) {
	err := checkClientPreflight(&config.ClientPlugin{Preflight: []config.ClientPreflight{
		{ID: "cli", Kind: "binary", Bin: "definitely-not-a-real-binary-xyz", Severity: "warning"},
	}})
	if err != nil {
		t.Fatalf("a warning must not stop the link: %v", err)
	}
}

func TestCheckClientPreflightNamesEveryBlockingFailure(t *testing.T) {
	err := checkClientPreflight(&config.ClientPlugin{Preflight: []config.ClientPreflight{
		{ID: "one", Kind: "binary", Bin: "definitely-not-real-one"},
		{ID: "two", Kind: "binary", Bin: "definitely-not-real-two"},
	}})
	if err == nil {
		t.Fatal("blocking failures must stop the link")
	}
	for _, id := range []string{"one", "two"} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("error = %q, want it to name %q too", err, id)
		}
	}
}

func TestCheckClientPreflightNoChecksIsNil(t *testing.T) {
	if err := checkClientPreflight(&config.ClientPlugin{}); err != nil {
		t.Fatalf("a client with no checks must pass: %v", err)
	}
}

// remotePreflightOrigin builds a Doc whose fake origin runs the exec
// verb by executing the command it is handed. The script records every
// command in $CALLS, so a test can prove the reachability probe ran
// before the checks.
//
// The stub dir holds the commands the checks look for, and it comes
// first on PATH, so the stubs shadow any real command of the same name;
// a command with no stub still resolves from /usr/bin:/bin.
func remotePreflightOrigin(t *testing.T, stubs map[string]string) (*config.Doc, config.Machine, string) {
	t.Helper()
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "origins", "fake")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stubDir := filepath.Join(dir, "stubs")
	if err := os.MkdirAll(stubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(stubDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(dir, "calls")
	// The command is the last argv element: the kit wraps it in the
	// issue #109 env-clearing prefix and the login bash flags, so the
	// position of the command text depends on the origin type.
	script := "#!/usr/bin/env bash\ncmd=\"${@: -1}\"\necho \"$cmd\" >> \"$CALLS\"\n" +
		"export PATH=\"" + stubDir + ":/usr/bin:/bin\"\n" +
		"if [ \"$REACHABLE\" = \"0\" ]; then exit 1; fi\n" +
		"bash -c \"$cmd\"\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "origin.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"origins":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CALLS", calls)
	t.Setenv("REACHABLE", "1")

	instance := "work1"
	d := &config.Doc{
		Dir: dir,
		Config: &config.Config{
			Origins:  map[string]config.Origin{instance: {Type: "fake"}},
			Machines: map[string]config.Machine{"box": {Origin: &instance}},
		},
		Origins: map[string]*config.OriginPlugin{
			"fake": {Name: "fake", Verbs: []string{"exists", "exec", "push"}},
		},
		Components: map[string]*config.Component{},
	}
	m := config.Machine{Origin: &instance}
	return d, m, calls
}

func remotePreflightCtx(t *testing.T, d *config.Doc, m config.Machine) *ctx {
	t.Helper()
	mc, err := newCtx(d, "box", m)
	if err != nil {
		t.Fatal(err)
	}
	return mc
}

// An unreachable target is its own outcome: the checks did not run, so
// the error carries the unreachable code and never reads as a missing
// binary or as a pass.
func TestCheckClientRemotePreflightUnreachableIsDistinct(t *testing.T) {
	d, m, _ := remotePreflightOrigin(t, nil)
	t.Setenv("REACHABLE", "0")
	mc := remotePreflightCtx(t, d, m)
	c := &config.ClientPlugin{Name: "t3", Preflight: []config.ClientPreflight{
		{ID: "cli", Kind: "binary", Bin: "t3", Side: "remote"},
	}}
	err := checkClientRemotePreflight(mc, c)
	if err == nil {
		t.Fatal("an unreachable target must stop the link")
	}
	code, ok := clientcheck.ExitCode(err)
	if !ok || code != clientcheck.CodeUnreachable {
		t.Fatalf("exit code = %d, %v, want %d", code, ok, clientcheck.CodeUnreachable)
	}
}

// A reachable target missing the runtime fails with the missing-binary
// code, and the reachability probe ran before the checks.
func TestCheckClientRemotePreflightMissingBinaryIsDistinct(t *testing.T) {
	d, m, calls := remotePreflightOrigin(t, nil)
	mc := remotePreflightCtx(t, d, m)
	c := &config.ClientPlugin{Name: "t3", Preflight: []config.ClientPreflight{
		{ID: "cli", Kind: "binary", Bin: "no-such-t3-binary-xyz", Side: "remote"},
	}}
	err := checkClientRemotePreflight(mc, c)
	if err == nil {
		t.Fatal("a missing remote binary must stop the link")
	}
	code, ok := clientcheck.ExitCode(err)
	if !ok || code != clientcheck.CodeMissingBinary {
		t.Fatalf("exit code = %d, %v, want %d", code, ok, clientcheck.CodeMissingBinary)
	}
	got := callsFile(t, calls)
	first := strings.SplitN(got, "\n", 2)[0]
	// The reachability probe runs first, in the login shell with the
	// link script's PATH export ahead of it. The argv is the issue #109
	// eval program, whose last quoted word is the probe script.
	if !strings.HasSuffix(first, "; true'") {
		t.Errorf("first call = %q, want the reachability probe", first)
	}
}

// A failing probe carries the exit-code class it declared, so a wrong
// pairing mode is distinguishable from a protocol mismatch.
func TestCheckClientRemotePreflightProbeFailureClass(t *testing.T) {
	d, m, _ := remotePreflightOrigin(t, map[string]string{
		"systemctl": "#!/bin/sh\nexit 3\n",
	})
	mc := remotePreflightCtx(t, d, m)
	c := &config.ClientPlugin{Name: "t3", Preflight: []config.ClientPreflight{
		{ID: "svc", Kind: "probe", Command: "systemctl --user is-active t3code.service", Failure: "wrong_mode", Side: "remote"},
	}}
	err := checkClientRemotePreflight(mc, c)
	if err == nil {
		t.Fatal("a failing remote probe must stop the link")
	}
	code, ok := clientcheck.ExitCode(err)
	if !ok || code != clientcheck.CodeWrongMode {
		t.Fatalf("exit code = %d, %v, want %d", code, ok, clientcheck.CodeWrongMode)
	}
}

// A client with no remote checks runs nothing on the target: no
// reachability probe, no checks, no error.
func TestCheckClientRemotePreflightSkipsALocalOnlyClient(t *testing.T) {
	d, m, calls := remotePreflightOrigin(t, nil)
	mc := remotePreflightCtx(t, d, m)
	c := &config.ClientPlugin{Name: "t3", Preflight: []config.ClientPreflight{
		{ID: "cli", Kind: "binary", Bin: "t3", Side: "local"},
	}}
	if err := checkClientRemotePreflight(mc, c); err != nil {
		t.Fatalf("checkClientRemotePreflight = %v, want nil", err)
	}
	if got := callsFile(t, calls); got != "" {
		t.Errorf("calls = %q, want no remote command for a local-only client", got)
	}
}
