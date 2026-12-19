package status

import (
	"fmt"

	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// t3BrowserSandboxCheck is the remote command that reports whether the T3
// component's built-in browser can start its sandbox on the machine. The
// operator can opt out with T3CODE_SERVER_BROWSER_SANDBOX=0 in the
// server's environment.
//
// The command exits 0 when the browser can start and non-zero when it
// cannot, so the probe contract stays "exit 0 is healthy". The two
// non-zero codes name different failures, because the remedy is
// different:
//
//	1 - the kernel restricts unprivileged user namespaces AND the AppArmor
//	    profile is missing. The profile has to be installed on the host.
//	    This verdict is reached BEFORE the browser is looked for, because
//	    upstream's own check answers the same way: `sudo t3 browser setup`
//	    installs the browser and the profile together, so a host that has
//	    not run it yet is told to run it, whatever state its browser is
//	    in.
//	2 - the browser was launched and printed "No usable sandbox" while the
//	    AppArmor profile is on disk. This is the container case: a guest
//	    (LXC, Incus, LXD) whose own host also restricts user namespaces
//	    loads the profile inside the guest and still cannot sandbox,
//	    because the host-level restriction is what denies CLONE_NEWUSER.
//	    The profile has to be loaded on the container's HOST.
//	3 - the check could not verify the launch: the probe ran as root
//	    without a user to drop to, the browser itself refused to run as
//	    root, or the browser was installed but its launch failed or timed
//	    out for a reason the check does not recognise (a broken install, a
//	    missing shared library). Nothing was proven either way.
//
// Upstream's own check (PreviewBrowserHost.sandboxBlocked) is a
// file-exists test and has the same gap; upstream PR pingdotgg/t3code#38233
// adds the launch test this mirrors. A profile on disk can be unloaded, and
// a profile on disk in a container guest can be irrelevant, so only a
// failed launch proves the sandbox cannot start - and only a launch that
// ran proves it can. The AppArmor restriction flag is therefore NOT a
// short-circuit: a host can deny user namespaces another way
// (kernel.unprivileged_userns_clone=0, user.max_user_namespaces=0,
// seccomp), and the flag reads 0 there while the sandbox is just as
// blocked. The flag only picks the remedy once the launch has failed.
//
// The base dir is resolved the way upstream resolves it: T3CODE_HOME from
// the environment, then from the systemd drop-in install.sh writes
// (Environment="T3CODE_HOME=..."), then ~/.t3. A probe that runs without
// the unit's environment would otherwise look under ~/.t3, find no
// browser, and report healthy while the real home holds one.
//
// Every host-dependent read goes through an external command (uname, cat,
// grep, sed, id) rather than a shell builtin on an absolute path, so the
// check can be exercised in a test with stub binaries.
//
// The script is ONE line. An origin adapter joins argv into a single shell
// command with bash's `printf ' %q'`, which renders an argument containing
// a newline as `$'...\n...'` ANSI-C quoting. A POSIX shell on the far
// side does not understand that form and collapses the newline, so a
// multi-line script arrives as one mangled word and the check reports
// "blocked" on every host. A single line survives the join under every
// shell.
//
// The opt-out is read from every place an operator may have put it:
// upstream's {T3CODE_HOME}/service.env, the userdata/service.env stratum's
// own install script writes, and a systemd drop-in under the unit's .d
// directory (the mechanism upstream documents for a systemd install). A
// host that opted out by any of them is not reported blocked. The profile
// path and the restriction flag are upstream's constants.
//
// The drop-in scan covers the user, system and vendor drop-in directories
// systemd itself reads, and matches the opt-out anywhere on an
// `Environment=` line, because systemd allows several assignments on one
// line (`Environment=T3CODE_SERVER_BROWSER_SANDBOX=0 PATH=/x`).
//
// The browser lives under the T3 base dir at
// tools/chrome-headless-shell/<platform>/<version>/chrome-headless-shell,
// which is where upstream's own installedBrowser looks. A host with no
// browser yet is NOT reported blocked: "not installed yet" is a different
// state from "installed and cannot start", and a fresh host has no browser
// at all. The launch is capped at 15 seconds, the cap upstream uses.
//
// Chrome will not start its sandbox as root (crbug.com/638180), so the
// launch runs as the invoking user when the probe happens to run as root.
const t3BrowserSandboxCheck = `[ "$(uname -s)" = Linux ] || exit 0; sandbox_opt_out() { grep -qsE '^[[:space:]]*(export[[:space:]]+)?T3CODE_SERVER_BROWSER_SANDBOX="?0"?[[:space:]]*$' "$1"; }; t3home="${T3CODE_HOME:-}"; for dropin in "$HOME"/.config/systemd/user/t3code.service.d/*.conf /etc/systemd/user/t3code.service.d/*.conf /usr/lib/systemd/user/t3code.service.d/*.conf /usr/local/lib/systemd/user/t3code.service.d/*.conf; do [ -f "$dropin" ] || continue; grep -qsE '^[[:space:]]*Environment=("?|[[:space:]])(.*[[:space:]"])?T3CODE_SERVER_BROWSER_SANDBOX="?0"?(["[:space:]]|$)' "$dropin" && exit 0; [ -n "$t3home" ] || t3home=$(sed -nE 's/.*[= "]T3CODE_HOME=([^"]*)"[[:space:]]*$/\1/p; s/.*[= "]T3CODE_HOME="([^"]*)".*/\1/p; s/.*[= "]T3CODE_HOME=([^"[:space:]]*).*/\1/p' "$dropin" | head -n 1); done; t3home="${t3home:-$HOME/.t3}"; for env_file in "$t3home/service.env" "$HOME/.t3/userdata/service.env"; do [ -f "$env_file" ] || continue; sandbox_opt_out "$env_file" && exit 0; done; restricted=0; [ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns 2>/dev/null)" = 1 ] && restricted=1; profile=0; cat /etc/apparmor.d/t3-chrome-headless-shell >/dev/null 2>&1 && profile=1; [ "$restricted" = 1 ] && [ "$profile" = 0 ] && exit 1; browser=""; for candidate in "$t3home"/tools/chrome-headless-shell/*/*/chrome-headless-shell; do [ -x "$candidate" ] && { browser="$candidate"; break; }; done; [ -n "$browser" ] || exit 0; launch=""; if [ "$(id -u)" = 0 ]; then if [ -n "${SUDO_USER:-}" ] && command -v runuser >/dev/null 2>&1; then launch="runuser -u $SUDO_USER"; else exit 3; fi; fi; runner=""; command -v timeout >/dev/null 2>&1 && runner="timeout 15"; out="$($runner $launch "$browser" --headless --dump-dom about:blank 2>&1)"; rc=$?; case "$out" in *"No usable sandbox"*) if [ "$profile" = 1 ]; then exit 2; fi; exit 1 ;; *"Running as root without --no-sandbox"*) exit 3 ;; esac; [ "$rc" = 0 ] || exit 3; exit 0`

// t3BrowserSandboxProbe probes the browser sandbox of one machine's t3
// component. The component's own probe covers `t3 --version`; this covers
// the host setup the browser needs on first use, which the install script
// runs best-effort and which a host without passwordless sudo - or one
// applied before that step existed - still lacks. Without it the gap is
// invisible until a user opens a browser tab.
//
// A blocked sandbox is reported as an ADVISORY probe: the machine is up
// and its components are healthy, but one capability is unavailable until
// an operator runs one command on the host, and the command names the
// remedy. The install script treats the setup as best-effort, so the
// status side must not call the same condition a broken host - a host
// without passwordless sudo could never clear the failure.
//
// An ADVISORY probe is a claim about a HOST THAT IS HEALTHY: the note it
// produces says everything on the host works and one extra thing is
// missing. A probe that could not RUN proves no such thing - the host
// might be unreachable, the origin might be misconfigured, the command
// might be missing. So an execution error is an ordinary failure, and
// only the confirmed blocked result is advisory.
func t3BrowserSandboxProbe(script, originType, machine string, env map[string]string) Probe {
	// The check runs in a login shell for the PATH that runuser and
	// timeout live on. remoteexec.LoginArgv keeps that login shell and
	// applies the issue #109 env-clearing prefix.
	args := append([]string{"exec", machine, "--"}, remoteexec.LoginArgv(originType, t3BrowserSandboxCheck)...)
	code, err := runOrigin(script, args, env)
	if err != nil {
		return Probe{Component: "t3 browser sandbox", OK: false,
			Command: "browser sandbox check (" + err.Error() + ")"}
	}
	command := "browser sandbox configured"
	ok := code == 0
	advisory := false
	// Exit 1 means the AppArmor profile is missing on a host that needs
	// it; the remedy is installing it. Exit 2 means the launch failed
	// with "No usable sandbox" while the profile is on disk - the
	// container case, where the profile has to be loaded on the
	// container's host instead. Exit 3 and any other non-zero code mean
	// the check could not verify anything, which is an ordinary failure,
	// not an advisory: only a confirmed block (1 or 2) is advisory, because
	// the machine is up and the component is healthy and only an operator
	// on the host can clear those two.
	switch code {
	case 0:
	case 1:
		ok = false
		advisory = true
		command = "browser sandbox blocked - run 'sudo t3 browser setup' on the host"
	case 2:
		ok = false
		advisory = true
		command = "browser sandbox blocked - the AppArmor profile is on disk but the browser still cannot sandbox; if this machine is a container guest, load the profile on the container's HOST (apparmor_parser -r /etc/apparmor.d/t3-chrome-headless-shell) or set T3CODE_SERVER_BROWSER_SANDBOX=0 in the server's environment"
	case 3:
		ok = false
		command = "browser sandbox check could not verify the launch - the browser was installed but its launch failed or timed out for a reason the check does not recognise (a broken install, a missing shared library); re-run 'sudo t3 browser setup' on the host and then the check as the machine's user (a probe run as root cannot drop to a user and verify the launch)"
	default:
		ok = false
		command = fmt.Sprintf("browser sandbox check failed (exit %d) - the check itself did not complete", code)
	}
	return Probe{Component: "t3 browser sandbox", OK: ok, Advisory: advisory, Command: command}
}
