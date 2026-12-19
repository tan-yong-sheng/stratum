package apply

// Tests for the digest-tool trust rule.
//
// The rule decides, on the TARGET, whether the digest tool that tells the
// teardown whether machine.env still matches the receipt can be trusted.
//
// A candidate is trusted only when the object it resolves to is a regular
// file owned by the reference principal (the owner of "/" as seen at the
// target) with neither group-write nor other-write set, and the same holds
// for the link itself and for every directory the resolution passes
// through. Every helper is an absolute path. There is no PATH fallback.
//
// The mode-bit extraction is tested directly with synthetic mode strings,
// because a non-root test process cannot create root-owned files and so
// cannot isolate the mode checks from the owner check. The full owner/mode
// matrix is exercised in a container where the reference principal and the
// caller are different users.

// runShellFunc runs a shell snippet and returns its output, failing the
// test on a non-zero exit.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

func runShellFunc(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("shell: %v\n%s", err, out)
	}
	return string(out)
}

// TestModeExtraction pins the bit positions. Group-write is position 6 and
// other-write is position 9 of the 10-character ls mode field, which is
// index 5 and index 8 once the type character is stripped.
//
// The group-only and other-only cases are the ones a `-perm -022` test
// would miss.
func TestModeExtraction(t *testing.T) {
	// The three helpers are pure functions of the mode string; the
	// generated rule defines them.
	rule := trustedDigestRule(nil)
	// Keep only the function definitions (everything up to stratum_digest).
	cut := strings.Index(rule, "stratum_digest() {")
	if cut < 0 {
		t.Fatal("rule has no stratum_digest function")
	}
	helpers := rule[:cut]
	cases := []struct {
		mode   string
		typeCh string
		groupW string
		otherW string
	}{
		{"drwxr-xr-x", "d", "-", "-"},
		{"drwxrwxr-x", "d", "w", "-"}, // 0775: group-write ONLY
		{"drwx----w-", "d", "-", "w"}, // 0702: other-write ONLY
		{"drwxrwxrwx", "d", "w", "w"}, // 0777
		{"-rwxr-xr-x", "-", "-", "-"},
		{"-rwxrwxr-x", "-", "w", "-"},
		{"-rwx----w-", "-", "-", "w"},
		{"lrwxrwxrwx", "l", "w", "w"}, // a symlink's own mode
		// A file with an ACL carries a "+" after the permissions, and a
		// file with a SELinux context and no ACL carries a ".". Both
		// make the field LONGER than ten characters, so a helper that
		// strips a fixed number of characters from the end shifts every
		// position. These are the cases that broke the rule before.
		{"drwxr-xr-x+", "d", "-", "-"},
		{"drwxrwxr-x+", "d", "w", "-"},
		{"drwxr-xr-x.", "d", "-", "-"},
		{"-rwxr-xr-x+", "-", "-", "-"},
		{"-rwxrwxr-x+", "-", "w", "-"},
		{"lrwxrwxrwx+", "l", "w", "w"},
		{"lrwxrwxrwx.", "l", "w", "w"},
	}
	for _, c := range cases {
		script := helpers +
			"printf '%s|%s|%s' \"$(stratum_type " + shellQuote(c.mode) + ")\" " +
			"\"$(stratum_group_write " + shellQuote(c.mode) + ")\" " +
			"\"$(stratum_other_write " + shellQuote(c.mode) + ")\"\n"
		got := runShellFunc(t, script)
		want := c.typeCh + "|" + c.groupW + "|" + c.otherW
		if got != want {
			t.Errorf("mode %q: got %q, want %q", c.mode, got, want)
		}
	}
}

// digestOf runs the trust rule over the given candidate list and returns
// whatever digest it produced and its exit status.
func digestOf(t *testing.T, candidates []string, file string) (string, string) {
	t.Helper()
	script := trustedDigestRule(candidates) +
		"stratum_digest " + shellQuote(file) + " 2>/dev/null; echo \"rc=$?\"\n"
	argv := remoteexec.Argv("local", script)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("rule: %v\n%s", err, out)
	}
	text := string(out)
	digest := ""
	rc := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "rc=") {
			rc = strings.TrimPrefix(line, "rc=")
			continue
		}
		if digest == "" && len(line) == 64 && isSHA256(line) {
			digest = line
		}
	}
	return digest, rc
}

// makeTool writes a digest tool at path that reports the given digest for
// whatever file it is given.
func makeTool(t *testing.T, path, digest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nprintf '%s  %s\\n' " + digest + " \"$1\"\n"
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// systemDigestCandidate returns the first shipped candidate that exists on
// this host, or skips the test when none does. Tests that need a REAL
// trusted tool use this rather than a hardcoded path, so they do not
// depend on which digest tools a host ships.
func systemDigestCandidate(t *testing.T) string {
	t.Helper()
	for _, c := range trustedDigestCandidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	t.Skip("no system digest candidate exists on this host")
	return ""
}

// TestRuleUsesTheRealSystemTool: on an ordinary machine the absolute
// candidate is trusted and the digest is the real one.
func TestRuleUsesTheRealSystemTool(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root is refused as the reference principal")
	}
	systemDigestCandidate(t)
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("hello\n"))
	want := hex.EncodeToString(sum[:])
	got, rc := digestOf(t, trustedDigestCandidates, file)
	if rc != "0" {
		t.Errorf("a clean system candidate should be used, rc=%s", rc)
	}
	if got != want {
		t.Errorf("digest = %q, want %q", got, want)
	}
}

// TestStartupHooksDoNotReachTheRule: the rule is invoked through
// remoteexec.Argv, which passes --noprofile --norc -p. A BASH_ENV file and
// an exported function planted by the caller must not change the digest.
//
// Each poison has its own control, because they are stopped by different
// mechanisms and a combined poison can cancel itself out: an exported
// function import overwrites the BASH_ENV definition, and the rule's own
// exported-function cleanup then removes it, so a plain "bash -c" carrying
// BOTH poisons returns the real digest and proves nothing.
//
//   - BASH_ENV: -p stops bash reading it. The control is the SAME rule
//     under a plain "bash -c" with only BASH_ENV set; the poison must
//     break that invocation, or it is not live on this host.
//   - exported function: -p stops the import. The control is a plain
//     "bash -c" printf with only the function set; it must print FORGED,
//     or the import is not live on this host.
func TestStartupHooksDoNotReachTheRule(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root is refused as the reference principal")
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("hello\n"))
	want := hex.EncodeToString(sum[:])

	envDir := t.TempDir()
	bashEnv := filepath.Join(envDir, "bashenv")
	// A BASH_ENV that shadows printf with a lie.
	if err := os.WriteFile(bashEnv, []byte("printf() { echo FORGED; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	plainRule := trustedDigestRule(trustedDigestCandidates) +
		"stratum_digest " + shellQuote(file) + " 2>/dev/null; echo \"rc=$?\"\n"
	plainEnv := func(extra map[string]string) []string {
		env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
		for k, v := range extra {
			env = append(env, k+"="+v)
		}
		return env
	}

	// BASH_ENV alone.
	bashEnvOnly := map[string]string{"BASH_ENV": bashEnv}
	got, rc := digestOfEnv(t, trustedDigestCandidates, bashEnvOnly, file)
	if rc != "0" || got != want {
		t.Errorf("BASH_ENV changed the answer: got %q (rc=%q), want %q", got, rc, want)
	}
	cmd := exec.Command("bash", "-c", plainRule)
	cmd.Dir = t.TempDir()
	cmd.Env = plainEnv(bashEnvOnly)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plain rule with BASH_ENV: %v\n%s", err, out)
	}
	if strings.Contains(string(out), want) {
		t.Skip("BASH_ENV did not affect a plain bash -c on this host, so the hardened invocation proves nothing")
	}

	// The exported function alone.
	funcOnly := map[string]string{"BASH_FUNC_printf%%": "() { echo FORGED; }"}
	got, rc = digestOfEnv(t, trustedDigestCandidates, funcOnly, file)
	if rc != "0" || got != want {
		t.Errorf("an exported function changed the answer: got %q (rc=%q), want %q", got, rc, want)
	}
	cmd = exec.Command("bash", "-c", "printf '%s\\n' PROBE")
	cmd.Dir = t.TempDir()
	cmd.Env = plainEnv(funcOnly)
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("plain printf with an exported function: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "FORGED") {
		t.Skip("the exported function was not imported by a plain bash -c on this host, so the hardened invocation proves nothing")
	}
}

// The owner checks themselves - a caller-owned tool refused, a
// reference-owned one accepted, and the same pair for a directory - are
// covered by trusted_digest_owner_test.go, which calls the checks
// directly. Running the whole rule against such objects cannot tell
// WHICH check refused them, so those cases live there and not here.

// TestRuleRefusesACallerOwnedAncestor is the ancestor-chain check.
//
// The rule used to check only the candidate's OWN directory, and it read
// that directory with a DEREFERENCING read. So a candidate reached
// through a symlinked ancestor - attacker/bin -> /usr/bin, with the
// candidate at attacker/bin/sha256sum - was checked against /usr/bin and
// the caller-owned directory holding the link was never looked at.
//
// The kernel resolves the path lexically at exec time, so the caller who
// owns that directory can repoint the link between the check and the
// exec, and the exec runs a different program than the one inspected.
//
// This is a rule-contract violation as much as a hole: the rule says
// every directory the resolution passes through is checked, and a
// symlinked ancestor is one.
//
// The candidate lives under a directory that is NOT under /tmp, because
// /tmp is world-writable and the ancestor walk refuses it, which would
// make the test pass for the wrong reason.
func TestRuleRefusesACallerOwnedAncestor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the caller is root here; ownership cannot be distinguished")
	}
	dir := trustedTestDir(t)
	owned := filepath.Join(dir, "owned")
	if err := os.Mkdir(owned, 0o755); err != nil {
		t.Fatal(err)
	}
	// The link points at the directory that holds a REAL system digest
	// tool, so the candidate resolves to a trusted object and every check
	// on the target itself passes. The directory is derived from the
	// shipped candidate list rather than hardcoded, so the test does not
	// depend on which digest tools the host ships.
	toolDir, toolBase := filepath.Split(systemDigestCandidate(t))
	bin := filepath.Join(owned, "bin")
	if err := os.Symlink(strings.TrimSuffix(toolDir, "/"), bin); err != nil {
		t.Fatal(err)
	}
	cand := filepath.Join(bin, toolBase)
	got, rc := digestOf(t, []string{cand}, "/etc/hostname")
	if rc == "0" {
		t.Errorf("a candidate under a caller-owned ancestor must be refused, but it produced %q", got)
	}
	if got != "" {
		t.Errorf("a refused candidate must produce no digest, got %q", got)
	}
}

// TestRuleRefusesAWorldWritableAncestor: the same shape, with the
// ancestor writable by everyone rather than owned by the caller.
func TestRuleRefusesAWorldWritableAncestor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the caller is root here; ownership cannot be distinguished")
	}
	dir := trustedTestDir(t)
	anc := filepath.Join(dir, "anc")
	if err := os.Mkdir(anc, 0o777); err != nil {
		t.Fatal(err)
	}
	// The link points at the directory that holds a REAL system digest
	// tool, so the candidate exists and resolves to a trusted object.
	// Without a real tool the candidate would not exist, the rule would
	// refuse it for that reason, and the test would pass without reaching
	// the ancestor check.
	tool := systemDigestCandidate(t)
	real := filepath.Dir(tool)
	if err := os.Symlink(real, filepath.Join(anc, "inner")); err != nil {
		t.Fatal(err)
	}
	cand := filepath.Join(anc, "inner", filepath.Base(tool))
	got, rc := digestOf(t, []string{cand}, "/etc/hostname")
	if rc == "0" {
		t.Errorf("a candidate under a world-writable ancestor must be refused, but it produced %q", got)
	}
}

// TestKitTeardownPathStripsLoaderEnv proves the environment the kit
// teardown hands to the origin script carries no loader variables.
//
// The trust rule clears LD_PRELOAD and friends from inside the shell it
// runs, but the dynamic loader has already mapped the library by then.
// The strip has to happen before bash starts, which is what
// runCaptureCleanEnv does for the teardown's exec.
func TestKitTeardownPathStripsLoaderEnv(t *testing.T) {
	t.Setenv("LD_PRELOAD", "/tmp/stratum-no-such.so")
	t.Setenv("LD_LIBRARY_PATH", "/tmp/stratum-no-such")
	t.Setenv("GLIBC_TUNABLES", "glibc.malloc.check=3")

	dir := t.TempDir()
	script := filepath.Join(dir, "origin.sh")
	body := "#!/usr/bin/env bash\n" +
		"if [ -n \"${LD_PRELOAD:-}\" ] || [ -n \"${LD_LIBRARY_PATH:-}\" ] || [ -n \"${GLIBC_TUNABLES:-}\" ]; then\n" +
		"  echo LEAKED\nelse\n  echo CLEAN\nfi\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	// Control: the plain path must still see the variables, or the
	// stripped path proves nothing.
	out, _, err := runCapture(script, []string{"exec", "m", "--", "true"}, nil)
	if err != nil {
		t.Fatalf("control runCapture: %v", err)
	}
	if !strings.Contains(out, "LEAKED") {
		t.Fatalf("the control did not see the loader variables, so the strip proves nothing: %q", out)
	}

	out, _, err = runCaptureCleanEnv(script, []string{"exec", "m", "--", "true"}, nil)
	if err != nil {
		t.Fatalf("runCaptureCleanEnv: %v", err)
	}
	if !strings.Contains(out, "CLEAN") || strings.Contains(out, "LEAKED") {
		t.Errorf("the clean path leaked loader variables: %q", out)
	}
}

// TestStripLoaderEnv pins what the strip keeps and what it drops.
func TestStripLoaderEnv(t *testing.T) {
	in := []string{
		"PATH=/usr/bin:/bin",
		"LD_PRELOAD=/tmp/evil.so",
		"LD_LIBRARY_PATH=/tmp/lib",
		"LD_AUDIT=libaudit.so",
		"GLIBC_TUNABLES=glibc.malloc.check=3",
		"HOME=/home/u",
		"NOTLD_PRELOAD=keepme",
		"NO_EQUALS",
	}
	out := stripLoaderEnv(in)
	want := []string{"PATH=/usr/bin:/bin", "HOME=/home/u", "NOTLD_PRELOAD=keepme", "NO_EQUALS"}
	if strings.Join(out, "\n") != strings.Join(want, "\n") {
		t.Errorf("stripLoaderEnv = %v, want %v", out, want)
	}
}
