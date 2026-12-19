package status

import (
	"github.com/tan-yong-sheng/stratum/internal/clientcheck"
	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// The remote side of a client's preflight checks, reported by
// `stratum status --live`.
//
// A client declares what the TARGET needs for the link to work: a
// runtime that must be on PATH, at a version at least some minimum. The
// checks are read-only, so they run here next to the component probes,
// and a failing one is a named problem instead of a surprise inside a
// shell script at link time.

// clientRemoteProbes runs the remote preflight checks of every client the
// machine links, and reports one probe per check.
//
// A transport failure is reported as its own probe: the checks did not
// run, so they are unknown rather than passed, and the report says so
// instead of showing nothing.
func clientRemoteProbes(d *config.Doc, script, originType, name string, env map[string]string, m config.Machine) []Probe {
	var out []Probe
	for _, clientName := range m.Clients {
		c := d.Clients[clientName]
		if c == nil {
			continue
		}
		commands := remoteCheckCommands(c)
		// The checks run in a login shell for the PATH the link script
		// uses. remoteexec.LoginArgv keeps that login shell and applies
		// the issue #109 env-clearing prefix.
		findings, rerr := clientcheck.RemoteFindings(c, func(cmd string) (string, int, error) {
			return runOriginCapture(script,
				append([]string{"exec", name, "--"},
					remoteexec.LoginArgv(originType, clientcheck.RemotePathExport+cmd)...), env)
		})
		if rerr != nil {
			out = append(out, Probe{
				Component: clientName + " preflight",
				OK:        false,
				Command:   "remote checks",
				Detail:    "target unreachable, checks did not run: " + rerr.Error(),
			})
			continue
		}
		// A failed check can also be a dropped connection that surfaced
		// as a non-zero exit rather than a transport error. Re-probe
		// reachability before believing it: a target that no longer
		// answers `true` did not fail the check, it became unreachable.
		unreachable := false
		for _, f := range findings {
			if f.OK {
				continue
			}
			_, code, perr := runOriginCapture(script,
				append([]string{"exec", name, "--"},
					remoteexec.LoginArgv(originType, clientcheck.RemotePathExport+"true")...), env)
			unreachable = perr != nil || code != 0
			break
		}
		if unreachable {
			out = append(out, Probe{
				Component: clientName + " preflight",
				OK:        false,
				Command:   "remote checks",
				Detail:    "target unreachable, checks did not run",
			})
			continue
		}
		for _, f := range findings {
			out = append(out, Probe{
				Component: clientName + " preflight " + f.ID,
				OK:        f.OK,
				Command:   commands[f.ID],
				Detail:    f.Detail,
				// A warning check that fails reports a degraded
				// capability, not a broken machine: the host is up
				// and everything on it works, it just cannot do one
				// extra thing.
				Advisory: !f.OK && !f.Blocking(),
			})
		}
	}
	return out
}

// remoteCheckCommands maps each remote preflight check's id to the
// command the operator declared, for display. It is the check itself,
// not the wrapper the kit runs it through.
func remoteCheckCommands(c *config.ClientPlugin) map[string]string {
	m := map[string]string{}
	for _, p := range c.Preflight {
		if p.Side != clientcheck.SideRemote {
			continue
		}
		switch p.Kind {
		case "probe":
			m[p.ID] = p.Command
		case "binary":
			m[p.ID] = p.Bin
		case "min_version":
			m[p.ID] = p.Bin + " --version"
		}
	}
	return m
}
