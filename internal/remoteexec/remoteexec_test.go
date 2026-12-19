package remoteexec

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// wantLoaderVars is the loader set the tests expect, written out here
// rather than read from the package so a regression in the package cannot
// also update the expectation.
func wantLoaderVars() []string {
	return []string{
		"LD_ASSUME_KERNEL", "LD_AUDIT", "LD_BIND_NOW", "LD_BIND_NOT",
		"LD_DEBUG", "LD_DEBUG_OUTPUT", "LD_DEBUG_LIBRARIES", "LD_DYNAMIC_WEAK",
		"LD_HWCAP_MASK", "LD_LIBRARY_PATH", "LD_ORIGIN_PATH", "LD_PRELOAD",
		"LD_PROFILE", "LD_PROFILE_OUTPUT", "LD_SHOW_AUXV",
		"LD_TRACE_LOADED_OBJECTS", "LD_TRACE_PRELINKING", "LD_USE_LOAD_BIAS",
		"LD_VERBOSE", "LD_WARN", "LD_POINTER_GUARD",
		"GLIBC_TUNABLES", "BASH_ENV", "ENV",
	}
}

// wantProgram builds the eval program the tests expect, independently of
// the package's builder.
func wantProgram(args ...string) string {
	var b strings.Builder
	b.WriteString("command unset")
	for _, v := range wantLoaderVars() {
		b.WriteString(" " + v)
	}
	b.WriteString("; command exec")
	for _, a := range args {
		b.WriteString(" '" + strings.ReplaceAll(a, "'", `'\''`) + "'")
	}
	return b.String()
}

// The hardened shape is the whole point of issue #109: the loader variables
// must be unset by the shell that spawns the script shell, and the script
// shell must read no startup file. These tests lock the argv so a later
// edit cannot silently drop the unset or the flags.
func TestArgvShellParsedOrigin(t *testing.T) {
	got := Argv("ssh", "echo hi")
	want := []string{"eval", wantProgram("bash", "--noprofile", "--norc", "-p", "-c", "echo hi")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Argv(ssh) = %q, want %q", got, want)
	}
}

func TestArgvDirectExecOrigin(t *testing.T) {
	for _, originType := range []string{"local", "sandscale"} {
		got := Argv(originType, "echo hi")
		want := []string{"bash", "--noprofile", "--norc", "-p", "-c", "echo hi"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Argv(%s) = %q, want %q", originType, got, want)
		}
	}
}

func TestLoginArgvShellParsedOrigin(t *testing.T) {
	got := LoginArgv("ssh", "probe")
	want := []string{"eval", wantProgram("bash", "-l", "-c", "probe")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoginArgv(ssh) = %q, want %q", got, want)
	}
}

func TestLoginArgvDirectExecOrigin(t *testing.T) {
	for _, originType := range []string{"local", "sandscale"} {
		got := LoginArgv(originType, "probe")
		want := []string{"bash", "-lc", "probe"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("LoginArgv(%s) = %q, want %q", originType, got, want)
		}
	}
}

// An origin type this package does not know is assumed to parse the argv
// as a shell command, so it gets the hardened eval shape. The plain shape
// is only for the origins known to exec the argv directly; guessing wrong
// there would hand a shell-parsed origin an `eval` it would read as a
// program name.
func TestUnknownOriginTypeGetsTheHardenedShape(t *testing.T) {
	got := Argv("some-custom-origin", "echo hi")
	want := []string{"eval", wantProgram("bash", "--noprofile", "--norc", "-p", "-c", "echo hi")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Argv(unknown) = %q, want %q", got, want)
	}
}

// The loader set must include every variable the loader acts on before
// main(), not just LD_PRELOAD: an interposer exported as LD_AUDIT or
// LD_LIBRARY_PATH would map the script shell just the same, and
// LD_TRACE_LOADED_OBJECTS or LD_SHOW_AUXV would break it. The list is
// glibc's documented set plus GLIBC_TUNABLES; a variable missing here is a
// hole in issue #109.
func TestLoaderVarsClearsTheLoaderSet(t *testing.T) {
	got := map[string]bool{}
	for _, v := range loaderVars {
		got[v] = true
	}
	for _, v := range []string{
		"LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "LD_ORIGIN_PATH",
		"LD_DEBUG", "LD_PROFILE", "LD_SHOW_AUXV", "LD_TRACE_LOADED_OBJECTS",
		"GLIBC_TUNABLES", "BASH_ENV", "ENV",
	} {
		if !got[v] {
			t.Errorf("loaderVars does not clear %s", v)
		}
	}
}

// The eval program must actually unset the variables in the shell that
// execs bash. This exports a poisoned environment INSIDE a shell that is
// already running (the way an rc file would), then runs the program: if
// any loader variable survived, bash would either act like ldd
// (LD_TRACE_LOADED_OBJECTS), print the aux vector (LD_SHOW_AUXV) or see
// the poisoned value, and the script's output would not be exactly "-".
func TestEvalProgramUnsetsLoaderVars(t *testing.T) {
	poison := []string{
		"LD_PRELOAD=1", "LD_AUDIT=1", "LD_LIBRARY_PATH=1", "LD_SHOW_AUXV=1",
		"LD_TRACE_LOADED_OBJECTS=1", "GLIBC_TUNABLES=glibc.malloc.check=3",
		"BASH_ENV=1", "ENV=1",
	}
	program := evalProgram("bash", "--noprofile", "--norc", "-p", "-c", `printf '%s\n' "$LD_PRELOAD-$LD_SHOW_AUXV"`)
	// export, not t.Setenv: the poison must be set by a shell that has
	// already started, so the loader has already run for it.
	wrapper := "export " + strings.Join(poison, " ") + "; " + program
	cmd := exec.Command("sh", "-c", wrapper)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("eval program failed: %v\n%s", err, out)
	}
	if got, want := string(out), "-\n"; got != want {
		t.Fatalf("script saw loader variables: got %q, want %q", got, want)
	}
}
