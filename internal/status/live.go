// Live status: the same read-only report as Status, plus probes run ON the
// machine. It is opt-in (--live) because it makes remote calls, and it never
// prints a secret value.
//
// A probe is a component's `probe` string - a shell command the component
// declares it is healthy when it exits 0. The kit runs it through the
// origin's exec verb and reports pass/fail. It does not interpret the output.

package status

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tan-yong-sheng/stratum/internal/clientcheck"
	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/plan"
	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// Live returns Status's config-level rows, then probes each selected
// machine's components over its origin.
//
// A machine that cannot be reached is a Problem, not a fatal error: one dead
// host must not hide the state of the others.
func Live(d *config.Doc, host string) (*Report, error) {
	r, err := statusReport(d, host, true)
	if err != nil {
		return nil, err
	}

	machines, err := selectedMachines(d, host)
	if err != nil {
		return nil, err
	}
	failed := make(map[string]bool)
	for _, name := range machines {
		idx := rowIndex(r.Machines, name)
		if idx < 0 {
			continue
		}
		m := d.Config.Machines[name]
		if m.Origin == nil {
			r.Machines[idx].Notes = append(r.Machines[idx].Notes, "live skipped: no origin (ssh machines are not probed)")
			continue
		}
		probes, err := probeMachine(d, name, m)
		if err != nil {
			msg := name + ": " + err.Error()
			r.Problems = append(r.Problems, msg)
			r.Machines[idx].Notes = append(r.Machines[idx].Notes, "live: "+err.Error())
			r.Machines[idx].State = StateFailed
			r.Machines[idx].settle()
			failed[name] = true
			continue
		}
		r.Machines[idx].Probes = probes
		for _, p := range probes {
			if p.OK {
				continue
			}
			if p.Advisory {
				// An advisory check reports a degraded capability, not a
				// broken component: the host is up and everything on it
				// works, it just cannot do one extra thing. Note it and
				// leave the machine's state alone.
				note := "degraded: " + p.Component
				if p.Command != "" {
					note += " (" + p.Command + ")"
				}
				if p.Detail != "" {
					note += ": " + p.Detail
				}
				r.Machines[idx].Notes = append(r.Machines[idx].Notes, note)
				continue
			}
			r.Problems = append(r.Problems, name+": probe "+p.Component+" failed")
		}
		r.Machines[idx].settle()
	}

	// Agent config drift: portable paths hashed on each machine and
	// compared across the fleet. Machine-local paths are excluded by the
	// agent contract.
	//
	// The comparison is fleet-wide even when a host filter is set: the
	// reference is the fleet's majority, so a host is judged against the
	// other machines, not against itself. checkAgentConfigDrift filters
	// what is REPORTED back to the selected host.
	agentDrift, err := checkAgentConfigDrift(d, host, failed)
	if err != nil {
		r.Problems = append(r.Problems, "agent config drift: "+err.Error())
	} else {
		r.Problems = append(r.Problems, agentDrift.Problems...)
		// Every finding is reported, matches included: a fleet whose
		// portable paths all agree has a path-level result too, and a
		// report that only shows the failures cannot say what matched.
		for _, f := range agentDrift.Findings {
			if f.State != AgentConfigMatch {
				r.Problems = append(r.Problems, fmt.Sprintf("%s: agent %s config %s on %s",
					f.Machine, f.Agent, f.State, f.Path))
			}
		}
		// Add the per-path verdicts to each machine's notes, so the machine
		// row says which path drifted or is missing instead of only that
		// something did.
		for i := range r.Machines {
			drifted := false
			for _, f := range agentDrift.Findings {
				if f.Machine != r.Machines[i].Name {
					continue
				}
				r.Machines[i].Notes = append(r.Machines[i].Notes,
					fmt.Sprintf("agent %s %s: %s", f.Agent, f.State, f.Path))
				if f.State != AgentConfigMatch {
					drifted = true
				}
			}
			// A drifting or missing portable path makes the machine's
			// config wrong, so the row says so. A higher-priority
			// verdict - failed, blocked, missing - stands: the machine
			// is worse than merely drifting, and that is what the row
			// must report.
			if drifted && r.Machines[i].State == StateOK {
				r.Machines[i].State = StateDrift
			}
			// settle() decides the row's state from the facts collected
			// about it, and it is called again because the drift verdict
			// is a new fact. It keeps a higher-priority state as it is.
			r.Machines[i].settle()
		}
	}

	r.Summary, r.Next = statusSummary(r.Machines)
	return r, nil
}

func rowIndex(rows []MachineRow, name string) int {
	for i, row := range rows {
		if row.Name == name {
			return i
		}
	}
	return -1
}

// probeMachine runs each component's probe on one machine.
func probeMachine(d *config.Doc, name string, m config.Machine) ([]Probe, error) {
	ordered, err := plan.OrderComponents(d, m.Components)
	if err != nil {
		return nil, err
	}

	script, env, originType, err := originFor(d, m)
	if err != nil {
		return nil, err
	}

	// One reachability check first: if the machine is down, every probe would
	// fail the same way and say nothing useful.
	if code, err := runOrigin(script, []string{"exec", name, "--", "true"}, env); err != nil {
		return nil, fmt.Errorf("unreachable: %w", err)
	} else if code != 0 {
		return nil, fmt.Errorf("unreachable: origin exec exited %d", code)
	}

	var out []Probe
	for _, compName := range ordered {
		c := d.Components[compName]
		if c == nil || c.Probe == "" {
			continue
		}
		// The probe runs in a login shell so the PATH the install scripts
		// export is in effect. remoteexec.LoginArgv keeps that login shell
		// and, for shell-parsed origins, applies the issue #109
		// env-clearing program, so the probe shell is born unmapped.
		args := append([]string{"exec", name, "--"}, remoteexec.LoginArgv(originType, c.Probe)...)
		code, err := runOrigin(script, args, env)
		if err != nil {
			out = append(out, Probe{Component: compName, OK: false, Command: c.Probe + " (" + err.Error() + ")"})
			continue
		}
		out = append(out, Probe{Component: compName, OK: code == 0, Command: c.Probe})
	}
	// The clients the machine links declare their own remote checks: a
	// runtime that must be on the target for the link to work. They are
	// read-only, so they run with the probes.
	out = append(out, clientRemoteProbes(d, script, originType, name, env, m)...)

	// The t3 component's built-in browser needs a one-time host setup that
	// its own probe does not cover: on hosts that restrict unprivileged user
	// namespaces, Chrome's sandbox cannot start until `sudo t3 browser setup`
	// installs the AppArmor profile. The install script runs it best-effort,
	// but a host without passwordless sudo - or one applied before that step
	// existed - still has the gap, and the gap is invisible until a user
	// opens a browser tab. Report it so status --live names it.
	//
	// The check is advisory. The setup is best-effort by contract - a host
	// without passwordless sudo still gets a working T3 server, just not
	// the built-in browser - so a missing browser is a degraded capability,
	// not a broken component. Failing the machine would report a
	// successfully-deployed host as broken, and the operator could not
	// clear it without passwordless sudo.
	if slices.Contains(ordered, "t3") {
		out = append(out, t3BrowserSandboxProbe(script, originType, name, env))
	}
	return out, nil
}

// originFor resolves the origin adapter script, its environment and its
// plugin type for a machine, without creating a context (status must not
// mutate anything). The type selects the remoteexec argv shape.
func originFor(d *config.Doc, m config.Machine) (string, map[string]string, string, error) {
	inst, ok := d.Config.Origins[*m.Origin]
	if !ok {
		return "", nil, "", fmt.Errorf("origin %q is not declared", *m.Origin)
	}
	script, env, err := originForInstance(d, *m.Origin, inst, m.OriginSettings)
	if err != nil {
		return "", nil, "", err
	}
	return script, env, inst.Type, nil
}

// originForInstance resolves an origin adapter and env from the instance
// alone, so a verb that acts on the account rather than one machine (list)
// can use the same auth path.
func originForInstance(d *config.Doc, instance string, inst config.Origin, overrides map[string]any) (string, map[string]string, error) {
	script := filepath.Join(d.PluginDir("origins", inst.Type), "origin.sh")
	if _, err := os.Stat(script); err != nil {
		return "", nil, fmt.Errorf("origin %s adapter missing: %w", inst.Type, err)
	}

	env := map[string]string{}
	auth, err := loadAuth(d.Dir)
	if err != nil {
		return "", nil, err
	}
	if instAuth, ok := auth.Origins[instance]; ok {
		for k, v := range instAuth {
			if s, ok := v.(string); ok && s != "" {
				env[strings.ToUpper(inst.Type)+"_"+envKey(k)] = s
			}
		}
	}
	for k, v := range config.MergeOriginSettings(inst, overrides) {
		env["STRATUM_ORIGIN_"+envKey(k)] = v
	}
	return script, env, nil
}

// envKey mirrors the apply package's secret-safe env encoding, so an
// origin adapter reads the same variable name from status as from apply.
func envKey(k string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(k))
}

func runOrigin(script string, args []string, extraEnv map[string]string) (int, error) {
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = os.Environ()
	for k, v := range extraEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	// The adapter runs with the origin's credentials in its environment and
	// executes the probe on the remote host. Its output is swallowed: the
	// report needs the exit status, and a diagnostic that echoes an
	// authenticated request must not reach the terminal or a CI log.
	// A probe must not hang forever on a wedged machine either.
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0, nil
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), nil
		}
		return -1, err
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		return -1, fmt.Errorf("timed out after 30s")
	}
}

// originCaptureOutputCap bounds how much of a captured command's output
// the report keeps. It is a tail: a preflight check's answer is at the
// end of what the command printed.
const originCaptureOutputCap = 64 * 1024

// runOriginCapture runs an origin.sh verb and returns what it printed
// and the exit code.
//
// It is runOrigin with the output kept. A preflight check needs the
// version a binary printed, so the output cannot be swallowed the way a
// probe's is. The output is bounded in size and by the same 30s wait, so
// a wedged machine cannot hang the report or fill its memory.
func runOriginCapture(script string, args []string, extraEnv map[string]string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{script}, args...)...)
	cmd.Env = os.Environ()
	for k, v := range extraEnv {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	// The adapter runs with the origin's credentials in its environment
	// and executes the command on the remote host. Kill the whole process
	// group on timeout: CommandContext kills only the adapter, and a
	// grandchild it spawned would otherwise be orphaned. WaitDelay bounds
	// the wait for an output pipe a killed grandchild still holds.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	var out clientcheck.TailWriter
	out.Limit = originCaptureOutputCap
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err == nil {
		return out.String(), 0, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ProcessState.Exited() {
		// The command exited on its own; its code is the answer, even
		// when the deadline expired as it did.
		return out.String(), ee.ExitCode(), nil
	}
	if ctx.Err() != nil {
		return out.String(), -1, fmt.Errorf("timed out after 30s")
	}
	return out.String(), -1, err
}
