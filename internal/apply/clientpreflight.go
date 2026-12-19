package apply

import (
	"fmt"

	"github.com/tan-yong-sheng/stratum/internal/clientcheck"
	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// checkClientPreflight runs the checks a client declares for the LOCAL
// side and reports each one. A blocking failure is returned as an error
// naming every failure, so one run says what is wrong instead of stopping
// at the first; a warning is printed and the link continues.
//
// It runs before pushClient, so a client whose binary is missing or too
// old is refused before anything is written on the target and before the
// link script can spend a pairing code.
func checkClientPreflight(c *config.ClientPlugin) error {
	return reportPreflight(c.Name, clientcheck.Check(c))
}

// checkClientRemotePreflight runs the checks a client declares for the
// REMOTE side, on the target.
//
// It runs before pushClient too, so a host that is missing the runtime
// the link script needs is refused before anything is written there and
// before a pairing token is minted. The checks are read-only: they look
// a binary up on PATH and ask it for its version.
func checkClientRemotePreflight(mc *ctx, c *config.ClientPlugin) error {
	remote := false
	for _, p := range c.Preflight {
		if p.Side == clientcheck.SideRemote {
			remote = true
			break
		}
	}
	if !remote {
		return nil
	}

	// Reachability first. A host that cannot run `true` is unreachable,
	// and an unreachable host is not a failed check: the checks did not
	// run. It gets its own exit code and is never read as a pass or as a
	// missing binary.
	if _, code, err := mc.capturePreflight("true"); err != nil {
		return clientcheck.Unreachable(c.Name, err)
	} else if code != 0 {
		return clientcheck.Unreachable(c.Name, fmt.Errorf("origin exec exited %d", code))
	}

	// The runner reports a transport failure as an error, distinct from
	// a check's non-zero exit. RemoteFindings stops at the first one and
	// returns it, so an unreachable target mid-run is the same outcome as
	// one that failed the reachability probe: the checks did not run. It
	// gets the unreachable code and can never read as a missing binary
	// or as a pass.
	findings, rerr := clientcheck.RemoteFindings(c, func(cmd string) (string, int, error) {
		return mc.capturePreflight(cmd)
	})
	if rerr != nil {
		fmt.Printf("[preflight] SKIPPED %s: target unreachable: %v\n", c.Name, rerr)
		return clientcheck.Unreachable(c.Name, rerr)
	}

	// A failed check can also be a dropped connection that surfaced as a
	// non-zero exit rather than a transport error. Re-probe reachability
	// before believing it: a target that no longer answers `true` did
	// not fail the check, it became unreachable.
	for _, f := range findings {
		if f.OK {
			continue
		}
		if _, code, err := mc.capturePreflight("true"); err != nil {
			fmt.Printf("[preflight] SKIPPED %s: target unreachable: %v\n", c.Name, err)
			return clientcheck.Unreachable(c.Name, err)
		} else if code != 0 {
			fmt.Printf("[preflight] SKIPPED %s: target unreachable: origin exec exited %d\n", c.Name, code)
			return clientcheck.Unreachable(c.Name, fmt.Errorf("origin exec exited %d", code))
		}
		break
	}
	return reportPreflight(c.Name, findings)
}

// capturePreflight runs one remote preflight command on the target in
// its login shell with the PATH the link script uses
// (clientcheck.RemotePathExport), and returns the combined output, exit
// code, and transport error.
func (c *ctx) capturePreflight(cmd string) (string, int, error) {
	// The check runs in a login shell for the PATH the link script uses.
	// remoteexec.LoginArgv keeps that login shell and applies the issue
	// #109 env-clearing prefix.
	args := append([]string{"exec", c.name, "--"}, remoteexec.LoginArgv(c.originType, clientcheck.RemotePathExport+cmd)...)
	return runCapture(c.script, args, c.env)
}

// reportPreflight prints each finding and returns an error naming every
// blocking failure.
func reportPreflight(client string, findings []clientcheck.Finding) error {
	if len(findings) == 0 {
		return nil
	}
	for _, f := range findings {
		state := "ok"
		if !f.OK {
			state = "FAIL"
			if !f.Blocking() {
				state = "WARN"
			}
		}
		fmt.Printf("[preflight] %s %s: %s\n", state, f.ID, f.Detail)
	}
	return clientcheck.FromFindings(client, findings)
}
