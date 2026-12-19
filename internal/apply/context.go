// Talking to the machine: the remote context and the few verbs the kit
// needs on the far side - make a directory, push a file, run a command,
// capture its output.

package apply

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

type ctx struct {
	d      *config.Doc
	name   string
	m      config.Machine
	script string
	env    map[string]string
	// originType is the plugin type of the machine's origin (ssh, local,
	// ...). remoteexec needs it to pick the argv shape the origin can
	// deliver: a shell-parsed origin takes the env-clearing prefix, a
	// direct-exec origin takes the plain shape.
	originType string
	// linking collects fresh client links for the fleet batch; nil on a
	// direct applyMachine call, which links each client immediately.
	linking *clientLinker
}

func newCtx(d *config.Doc, name string, m config.Machine) (*ctx, error) {
	if m.Origin == nil {
		return nil, fmt.Errorf("machine %s has no origin; apply supports origin-backed machines only", name)
	}
	inst, ok := d.Config.Origins[*m.Origin]
	if !ok {
		return nil, fmt.Errorf("origin %q is not declared in config.toml [origins]", *m.Origin)
	}
	script, err := originScript(d, inst.Type)
	if err != nil {
		return nil, err
	}
	env, err := originEnv(d, *m.Origin, inst, m)
	if err != nil {
		return nil, err
	}
	return &ctx{d: d, name: name, m: m, script: script, env: env, originType: inst.Type}, nil
}

func (c *ctx) mkdir(dirs []string) error {
	cmd := mkdirCommand(dirs)
	if cmd == "" {
		return nil
	}
	return c.exec(cmd, nil)
}

// mkdirCommand builds the mkdir command for the given directories.
//
// The paths are shell-quoted: a directory name with an apostrophe in it
// would otherwise close the quote and run the rest of the name as shell.
func mkdirCommand(dirs []string) string {
	if len(dirs) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		quoted = append(quoted, shellQuote(dir))
	}
	return "mkdir -p " + strings.Join(quoted, " ")
}

func (c *ctx) push(local, remote string) error {
	// The origin's files API is eventually consistent with `mkdir -p`:
	// a push issued right after the mkdir can 404 with missing_parent.
	// The PUT is idempotent, so retry briefly rather than fail the whole
	// apply on a race.
	var code int
	var err error
	var out string
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		out, code, err = runCapture(c.script, []string{"push", c.name, local, remote}, c.env)
		if err == nil && code == 0 {
			return nil
		}
		// A cooldown is not a race: the provider will not accept the
		// push until it wakes up, so retrying it three times only
		// wastes the attempt and hides the reason.
		if err == nil {
			if _, _, _, ok := asCooldown(errors.New(out), time.Now()); ok {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	if cerr := c.cooldownErr(out, "push "+remote); cerr != nil {
		return cerr
	}
	return fmt.Errorf("origin push exited %d", code)
}

// cooldownErr turns an origin's failed output into a cooldown when the
// provider said it is cooling down, and nil otherwise.
//
// The origin's output is kept in the error, so the reason a push failed is
// visible to the operator instead of only its exit code.
func (c *ctx) cooldownErr(out, what string) error {
	now := time.Now()
	at, reason, scope, ok := asCooldown(errors.New(out), now)
	if !ok {
		return nil
	}
	// The scope the provider named decides where the record lands:
	// machine scope for an idle sandbox, instance scope for a locked
	// account. applyMachines writes the record when it defers the
	// machine.
	return &cooldownErr{
		Machine:  c.name,
		Instance: originInstance(c.d, c.m),
		Scope:    scope,
		What:     what,
		RetryAt:  at,
		Reason:   reason,
	}
}

func (c *ctx) exec(cmd string, extraEnv map[string]string) error {
	return c.execRun(cmd, extraEnv, runCapture)
}

// execCleanEnv is exec with the loader variables stripped from the
// environment the origin script inherits. The kit teardown's trust rule
// decides what may be deleted, and the dynamic loader acts before the
// shell that rule runs has a chance to clear anything, so the variables
// must be gone before bash starts.
func (c *ctx) execCleanEnv(cmd string, extraEnv map[string]string) error {
	return c.execRun(cmd, extraEnv, runCaptureCleanEnv)
}

func (c *ctx) execRun(cmd string, extraEnv map[string]string, run func(string, []string, map[string]string) (string, int, error)) error {
	env := c.env
	if len(extraEnv) > 0 {
		env = map[string]string{}
		for k, v := range c.env {
			env[k] = v
		}
		for k, v := range extraEnv {
			env[k] = v
		}
	}
	args := append([]string{"exec", c.name, "--"}, c.remoteBashArgv(cmd)...)
	out, code, err := run(c.script, args, env)
	if out != "" {
		fmt.Print(out)
		if !strings.HasSuffix(out, "\n") {
			fmt.Println()
		}
	}
	if err != nil {
		return err
	}
	if code != 0 {
		if cerr := c.cooldownErr(out, "exec"); cerr != nil {
			return cerr
		}
		return fmt.Errorf("remote command exited %d", code)
	}
	return nil
}

// remoteBashArgv wraps a remote command in the hardened shell shape of
// issue #109: the env-clearing prefix is applied by the shell that spawns
// the script shell, and the script shell reads no profile, rc or BASH_ENV
// and imports no functions. The kit teardown's trust rule decides what may
// be deleted, so the shell that runs it must not be one the caller can
// influence.
func (c *ctx) remoteBashArgv(cmd string) []string {
	return remoteexec.Argv(c.originType, cmd)
}

// loginBashArgv is remoteBashArgv for a probe that needs a login shell's
// PATH.
func (c *ctx) loginBashArgv(cmd string) []string {
	return remoteexec.LoginArgv(c.originType, cmd)
}

// capture runs a remote command and returns its combined output.
func (c *ctx) capture(cmd string) (string, error) {
	args := append([]string{"exec", c.name, "--"}, c.remoteBashArgv(cmd)...)
	out, code, err := runCapture(c.script, args, c.env)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("remote command exited %d", code)
	}
	return out, nil
}

// probe runs a component's probe command on the machine and reports whether
// it passed, with its output. It uses a login shell so the PATH the install
// scripts export is in effect, matching how the probe is meant to be read.
func (c *ctx) probe(comp *config.Component) (bool, string, error) {
	if comp.Probe == "" {
		return false, "", fmt.Errorf("component %s has no probe", comp.Name)
	}
	cmd := "export PATH=\"$HOME/.local/bin:$HOME/.bun/bin:$HOME/.magpie/bin:$PATH\"; " + comp.Probe
	out, code, err := runCapture(c.script, append([]string{"exec", c.name, "--"}, c.loginBashArgv(cmd)...), c.env)
	if err != nil {
		return false, "", err
	}
	return code == 0, out, nil
}

// scratchCleanup removes a scratch directory apply created on the machine.
// It is best effort: callers decide whether failure matters.
func (c *ctx) scratchCleanup(dir string) error {
	return c.exec("rm -rf '"+dir+"'", nil)
}
