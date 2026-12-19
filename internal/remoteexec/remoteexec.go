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
// The shape below closes both:
//
//	LD_PRELOAD= BASH_ENV= ENV= exec bash --noprofile --norc -p -c <script>
//
// The env-clearing prefix is applied by the shell that SPAWNS the script
// shell, so the script shell is born unmapped. `exec` replaces that shell,
// so the exit status is the script's. `--noprofile --norc -p` reads no
// profile, no rc and no BASH_ENV and imports no functions.
//
// Origins differ in how they transport argv, and the shape has to match:
//
//   - ssh, instabox and altare parse the joined argv as a shell command, so
//     the assignment prefix is applied by that shell. This package returns
//     the prefix shape for them.
//   - local and sandscale exec the argv directly. A leading NAME=value would
//     be read as a program name there, so they keep the plain shape. They are
//     already safe: the Go side strips the loader variables before spawning
//     the adapter (internal/apply's runCaptureCleanEnv, internal/status's
//     probeEnv) and neither has a remote rc to source.
package remoteexec

// Argv returns the argv that runs cmd on an origin of the given plugin type,
// in a non-login shell.
func Argv(originType, cmd string) []string {
	if directExec(originType) {
		return []string{"bash", "--noprofile", "--norc", "-p", "-c", cmd}
	}
	return []string{
		"LD_PRELOAD=", "BASH_ENV=", "ENV=", "exec",
		"bash", "--noprofile", "--norc", "-p", "-c", cmd,
	}
}

// LoginArgv is Argv for a probe that needs a login shell's PATH. It keeps the
// login shell and its profile, which is the behavior an honest host expects,
// but applies the same env-clearing prefix so the login shell itself is born
// unmapped. The profile's own exports still apply to the probe.
func LoginArgv(originType, cmd string) []string {
	if directExec(originType) {
		return []string{"bash", "-lc", cmd}
	}
	return []string{
		"LD_PRELOAD=", "BASH_ENV=", "ENV=", "exec",
		"bash", "-l", "-c", cmd,
	}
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
