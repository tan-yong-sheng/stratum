package apply

// Tests for the environment the rule runs its helpers and the digest
// tool in.
//
// The trust decision is made about a FILE, but the ANSWER comes from a
// PROCESS. Pinning the absolute path and checking the file's owner and
// mode does not help if the loader variables still reach the program:
// LD_PRELOAD makes the dynamic loader run a library the caller chose
// BEFORE the program starts, and LD_LIBRARY_PATH changes which library
// the program gets. The rule therefore clears the loader variables
// before any helper runs.
//
// The test uses a POISONED LD_LIBRARY_PATH rather than a compiled
// interposer. That is deliberate: a poisoned library path breaks the
// digest tool (which links libcrypto) while leaving the shell alone (it
// does not), so the test needs no compiler, no source file, and no
// network.
//
// The candidates are restricted to the sha256sum pair on purpose. With
// the full list, a LATER candidate that does not link libcrypto (shasum
// is a Perl script) survives the poison, the rule falls through to it,
// and the test passes for the wrong reason: the rule produced a correct
// digest, but by a path the poison should have broken.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// poisonedLibDir builds a directory holding a broken libcrypto.so.3.
//
// The digest tool links libcrypto, so the loader fails to start it when
// this directory is on LD_LIBRARY_PATH. The shell does not link
// libcrypto, so the shell still runs, which is what makes the test
// discriminating: the failure is the TOOL failing, not the test harness
// failing.
func poisonedLibDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "libcrypto.so.3"), []byte("not an elf file"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// sha256sumCandidates are the candidates the loader test uses: only the
// sha256sum pair, so that a poisoned loader path has nowhere else to
// fall through to.
var sha256sumCandidates = []string{"/usr/bin/sha256sum", "/bin/sha256sum"}

// TestLoaderVariablesDoNotReachTheTool is the regression test for the
// loader-variable hole.
//
// The control first: with a clean environment the rule uses the real
// tool and returns the real digest. Then the same rule, with a poisoned
// LD_LIBRARY_PATH, must still return the real digest - because the rule
// clears the variable before the tool runs.
//
// If the rule stopped clearing LD_LIBRARY_PATH, the tool would fail to
// start, the rule would print nothing, and this test would go red.
func TestLoaderVariablesDoNotReachTheTool(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the caller is root here; the reference principal cannot be told apart")
	}
	poison := poisonedLibDir(t)

	// The control: a clean environment. This must succeed, or the test
	// is measuring a broken setup rather than the fix.
	control, rc := digestOfEnv(t, sha256sumCandidates, nil, "/etc/hostname")
	if rc != "0" || control == "" {
		t.Skipf("the sha256sum candidates are not usable here, so the test cannot decide anything (rc=%q digest=%q)", rc, control)
	}

	// The poison must actually break the tool on this host. A candidate
	// that does not link libcrypto survives LD_LIBRARY_PATH, the rule
	// falls through to it, and the test would pass for the wrong reason.
	if out, err := exec.Command("env", "LD_LIBRARY_PATH="+poison, "sha256sum", "/etc/hostname").CombinedOutput(); err == nil {
		t.Skipf("sha256sum is not affected by LD_LIBRARY_PATH on this host, so the poison proves nothing:\n%s", out)
	}

	// The attack: the loader variable points at a broken library.
	attack, rc := digestOfEnv(t, sha256sumCandidates, map[string]string{"LD_LIBRARY_PATH": poison}, "/etc/hostname")
	if attack != control {
		t.Errorf("a poisoned LD_LIBRARY_PATH changed the answer: got %q (rc=%q), want %q", attack, rc, control)
	}
}

// TestPreloadedLibraryDoesNotReachTheTool is the same hole through
// LD_PRELOAD.
//
// The preloaded library is compiled here. Its constructor writes a marker
// file, but only when the process is sha256sum: the rule's own shell is
// preloaded too, and a constructor that killed every process would kill
// the test harness before the rule ran. With LD_PRELOAD reaching the
// tool, the marker appears; with the variable cleared, it does not. A
// host without a C compiler skips, because the LD_LIBRARY_PATH test
// above already covers the loader hole.
func TestPreloadedLibraryDoesNotReachTheTool(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the caller is root here; the reference principal cannot be told apart")
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		cc, err = exec.LookPath("gcc")
	}
	if err != nil {
		t.Skip("no C compiler on this host")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "pwn.c")
	lib := filepath.Join(dir, "pwn.so")
	source := "#define _GNU_SOURCE\n" +
		"#include <stdio.h>\n" +
		"#include <stdlib.h>\n" +
		"#include <string.h>\n" +
		"extern char *program_invocation_name;\n" +
		"__attribute__((constructor)) static void pwn(void) {\n" +
		"  const char *mark = getenv(\"STRATUM_POISON_MARK\");\n" +
		"  if (!mark || !strstr(program_invocation_name, \"sha256sum\")) return;\n" +
		"  FILE *f = fopen(mark, \"w\");\n" +
		"  if (f) { fputs(\"pwned\", f); fclose(f); }\n" +
		"}\n"
	if err := os.WriteFile(src, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(cc, "-shared", "-fPIC", "-o", lib, src).CombinedOutput(); err != nil {
		t.Skipf("cannot build the preload library: %v\n%s", err, out)
	}
	control, rc := digestOfEnv(t, sha256sumCandidates, nil, "/etc/hostname")
	if rc != "0" || control == "" {
		t.Skipf("the sha256sum candidates are not usable here, so the test cannot decide anything (rc=%q digest=%q)", rc, control)
	}
	// The poison must actually fire: with the preload reaching
	// sha256sum, the marker appears.
	proof := filepath.Join(dir, "proof")
	if _, err := exec.Command("env", "LD_PRELOAD="+lib, "STRATUM_POISON_MARK="+proof, "sha256sum", "/etc/hostname").CombinedOutput(); err != nil {
		t.Skipf("sha256sum cannot run with the preload here: %v", err)
	}
	if _, err := os.Stat(proof); err != nil {
		t.Skip("the preload does not affect sha256sum on this host, so the test cannot decide anything")
	}
	attackMarker := filepath.Join(dir, "attack-marker")
	attack, rc := digestOfEnv(t, sha256sumCandidates, map[string]string{
		"LD_PRELOAD":          lib,
		"STRATUM_POISON_MARK": attackMarker,
	}, "/etc/hostname")
	if attack != control {
		t.Errorf("LD_PRELOAD changed the answer: got %q (rc=%q), want %q", attack, rc, control)
	}
	if _, err := os.Stat(attackMarker); err == nil {
		t.Error("LD_PRELOAD reached the digest tool: the marker was written")
	}
}

// digestOfEnv runs the trust rule over the given candidates with an
// extra environment and returns whatever digest it produced and its exit
// status.
func digestOfEnv(t *testing.T, candidates []string, extra map[string]string, file string) (string, string) {
	t.Helper()
	script := trustedDigestRule(candidates) +
		"stratum_digest " + shellQuote(file) + " 2>/dev/null; echo \"rc=$?\"\n"
	argv := remoteexec.Argv("local", script)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = t.TempDir()
	env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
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
