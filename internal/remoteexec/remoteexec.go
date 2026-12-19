// Package remoteexec builds the argv that runs a shell script on a target
// through an origin plugin.
//
// Issue #109: two classes forge a digest or security decision on a remote
// target, because the shell that runs the script is one the target account's
// rc files can influence.
//
//  1. Function shadow. The remote shell sources the target account's rc and
//     BASH_ENV before the script runs, so a function named like an absolute
//     path (for example /usr/bin/sha256sum) shadows the pinned digest tool.
//     Bash consults the function table before it execs, so the pinned path
//     does not reach the program the trust rule pinned.
//  2. Born mapped. On the ssh route the outer login shell sources the rc,
//     which can export LD_PRELOAD. An interposer that re-injects LD_PRELOAD
//     on execve keeps the inner script shell mapped, so the script's own
//     unset runs too late.
//
// The shape below closes both. For a shell-parsed origin the argv is:
//
//	eval '<unset every loader variable; exec bash --noprofile --norc -p -c <script>>'
//
// The remote shell runs eval, which unsets the loader variables in the
// shell that is about to exec bash, so bash is born unmapped. `exec`
// replaces that shell, so the exit status is the script's.
// `--noprofile --norc -p` reads no profile, no rc and no BASH_ENV and
// imports no functions.
//
// Unsetting, not emptying: LD_TRACE_LOADED_OBJECTS and LD_SHOW_AUXV act on
// mere presence, so an empty assignment word would still trigger them (and
// would break every command). A shell assignment word cannot unset a
// variable, and an intermediate process such as `env -u` would itself be
// born mapped, so the only place that can clear the environment is the
// shell that parses the command - which is what eval gives us.
//
// Origins differ in how they transport argv, and the shape has to match:
//
//   - ssh, instabox and altare parse the joined argv as a shell command, so
//     the eval program is parsed by that shell. This package returns the
//     eval shape for them.
//   - local and sandscale exec the argv directly. A leading `eval` would be
//     read as a program name there, so they keep the plain shape. They are
//     already safe: the Go side strips the loader variables before spawning
//     the adapter (internal/apply's runCaptureCleanEnv, internal/status's
//     probeEnv) and neither has a remote rc to source.
package remoteexec

import "strings"

// loaderVars are the variables the dynamic loader acts on before main()
// runs, plus the shell-startup files bash reads. They are unset, not
// emptied, because several of them act on mere presence.
//
// The list is glibc's documented loader set (man ld.so) plus GLIBC_TUNABLES
// and the two shell-startup variables. internal/apply's stripLoaderEnv and
// internal/status's probeEnv scrub the same boundary from the Go side for
// direct-exec origins; the two are kept in step by test.
var loaderVars = []string{
	"LD_ASSUME_KERNEL", "LD_AUDIT", "LD_BIND_NOW", "LD_BIND_NOT",
	"LD_DEBUG", "LD_DEBUG_OUTPUT", "LD_DEBUG_LIBRARIES", "LD_DYNAMIC_WEAK",
	"LD_HWCAP_MASK", "LD_LIBRARY_PATH", "LD_ORIGIN_PATH", "LD_PRELOAD",
	"LD_PROFILE", "LD_PROFILE_OUTPUT", "LD_SHOW_AUXV",
	"LD_TRACE_LOADED_OBJECTS", "LD_TRACE_PRELINKING", "LD_USE_LOAD_BIAS",
	"LD_VERBOSE", "LD_WARN", "LD_POINTER_GUARD",
	"GLIBC_TUNABLES", "BASH_ENV", "ENV",
}

// Argv returns the argv that runs cmd on an origin of the given plugin type,
// in a non-login shell.
func Argv(originType, cmd string) []string {
	if directExec(originType) {
		return []string{"bash", "--noprofile", "--norc", "-p", "-c", cmd}
	}
	return []string{"eval", evalProgram("bash", "--noprofile", "--norc", "-p", "-c", cmd)}
}

// LoginArgv is Argv for a probe that needs a login shell's PATH. It keeps the
// login shell and its profile, which is the behavior an honest host expects,
// but applies the same loader-clearing eval so the login shell itself is
// born unmapped. The profile's own exports still apply to the probe.
func LoginArgv(originType, cmd string) []string {
	if directExec(originType) {
		return []string{"bash", "-lc", cmd}
	}
	return []string{"eval", evalProgram("bash", "-l", "-c", cmd)}
}

// evalProgram returns the shell program the remote shell runs through eval:
// it unsets every loader variable in the current shell, then execs the given
// command. `command` suppresses function lookup, so a function named
// `unset` or `exec` in the remote account's rc cannot shadow the builtins.
func evalProgram(args ...string) string {
	var b strings.Builder
	b.WriteString("command unset")
	for _, v := range loaderVars {
		b.WriteString(" " + v)
	}
	b.WriteString("; command exec")
	for _, a := range args {
		b.WriteString(" " + shellQuote(a))
	}
	return b.String()
}

// shellQuote returns s as a POSIX single-quoted shell word. Every argument
// is quoted, safe or not: the eval program is parsed twice (once by the
// remote shell to recover the word, once by eval), so there is no benefit
// to leaving safe words bare and a quoting bug is easier to reason about
// when the rule is uniform.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// directExec reports whether an origin of this type execs the argv directly
// instead of parsing it as a shell command. The list is the set of shipped
// origins that do; a custom origin that execs directly must be added here.
func directExec(originType string) bool {
	switch originType {
	case "local", "sandscale":
		return true
	default:
		return false
	}
}
