package remoteexec

import (
	"reflect"
	"testing"
)

// The hardened shape is the whole point of issue #109: the env-clearing
// prefix must be applied by the shell that spawns the script shell, and the
// script shell must read no startup file. These tests lock the argv so a
// later edit cannot silently drop the prefix or the flags.
func TestArgvShellParsedOrigin(t *testing.T) {
	got := Argv("ssh", "echo hi")
	want := []string{
		"LD_PRELOAD=", "BASH_ENV=", "ENV=", "exec",
		"bash", "--noprofile", "--norc", "-p", "-c", "echo hi",
	}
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
	want := []string{
		"LD_PRELOAD=", "BASH_ENV=", "ENV=", "exec",
		"bash", "-l", "-c", "probe",
	}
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
// as a shell command, so it gets the hardened prefix shape. The plain
// shape is only for the origins known to exec the argv directly; guessing
// wrong there would hand a shell-parsed origin a leading NAME=value it
// would read as a program name.
func TestUnknownOriginTypeGetsTheHardenedShape(t *testing.T) {
	got := Argv("some-custom-origin", "echo hi")
	want := []string{
		"LD_PRELOAD=", "BASH_ENV=", "ENV=", "exec",
		"bash", "--noprofile", "--norc", "-p", "-c", "echo hi",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Argv(unknown) = %q, want %q", got, want)
	}
}
