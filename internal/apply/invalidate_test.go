package apply

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/lockfile"
	"github.com/tan-yong-sheng/stratum/internal/plan"
)

// invalidationOrigin wires a Doc to a fake origin that records every
// command it is asked to run, so a test can prove what the kit did on the
// machine.
//
// The fake answers `exists` with "yes", so apply reaches the component
// loop instead of the create path. Every `exec` is appended to the calls
// file, so a test can see which component's script ran.
func invalidationOrigin(t *testing.T) (*config.Doc, config.Machine, string) {
	t.Helper()
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "origins", "fake")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	script := `#!/usr/bin/env bash
case "$1" in
  exists) exit 0 ;;
  exec) echo "$*" >> "$CALLS" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(pluginDir, "origin.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"origins":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CALLS", calls)

	instance := "work1"
	d := &config.Doc{
		Dir: dir,
		Config: &config.Config{
			Origins:  map[string]config.Origin{instance: {Type: "fake"}},
			Machines: map[string]config.Machine{"box": {Origin: &instance}},
		},
		Origins: map[string]*config.OriginPlugin{
			"fake": {Name: "fake", Verbs: []string{"exists", "exec", "push"}},
		},
		Components: map[string]*config.Component{},
	}
	m := config.Machine{Origin: &instance}
	return d, m, calls
}

// writeComponent puts a component's scripts on disk under the kit
// directory, so pushComponent can find them.
func writeComponent(t *testing.T, d *config.Doc, name string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(d.Dir, "components", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, body := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// callsFile returns the recorded commands.
func callsFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(data)
}

// TestInvalidateRestartsTheInvalidatedComponent: a component that changed
// something invalidates the component it names, and the kit runs that
// component's restart script.
func TestInvalidateRestartsTheInvalidatedComponent(t *testing.T) {
	d, m, calls := invalidationOrigin(t)
	d.Components["router"] = &config.Component{
		Name: "router", Kind: config.KindConfigure, Program: "magpie",
		Invalidates: []string{"t3"},
	}
	d.Components["t3"] = &config.Component{
		Name: "t3", Kind: config.KindInstall, Restart: "restart.sh",
	}
	writeComponent(t, d, "router", map[string]string{
		"install.sh": "#!/usr/bin/env bash\nexit 0\n",
	})
	writeComponent(t, d, "t3", map[string]string{
		"restart.sh": "#!/usr/bin/env bash\necho restarted\n",
	})

	mc, err := newCtx(d, "box", m)
	if err != nil {
		t.Fatal(err)
	}
	if err := invalidate(mc, d.Components["router"], true, "/tmp/stratum-test", installedLock("t3")); err != nil {
		t.Fatal(err)
	}
	got := callsFile(t, calls)
	if !strings.Contains(got, "restart.sh") {
		t.Fatalf("calls = %q, want the restart script to run", got)
	}
}

// installedLock builds a lockfile that records the named components as
// applied on the machine.
func installedLock(names ...string) *lockfile.Lock {
	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{}}
	for _, n := range names {
		lock.Components[n] = lockfile.Record{Component: n, Kind: "install"}
	}
	return lock
}

// TestInvalidateDoesNothingWhenNothingChanged: a no-op run must not bounce
// a healthy daemon. That is the whole point of the change marker.
func TestInvalidateDoesNothingWhenNothingChanged(t *testing.T) {
	d, m, calls := invalidationOrigin(t)
	d.Components["router"] = &config.Component{
		Name: "router", Kind: config.KindConfigure, Program: "magpie",
		Invalidates: []string{"t3"},
	}
	d.Components["t3"] = &config.Component{
		Name: "t3", Kind: config.KindInstall, Restart: "restart.sh",
	}

	mc, err := newCtx(d, "box", m)
	if err != nil {
		t.Fatal(err)
	}
	if err := invalidate(mc, d.Components["router"], false, "/tmp/stratum-test", installedLock("t3")); err != nil {
		t.Fatal(err)
	}
	if got := callsFile(t, calls); got != "" {
		t.Fatalf("calls = %q, want nothing to run", got)
	}
}

// TestInvalidateSkipsAComponentWithNoRestartScript: a component that
// cannot be restarted cannot be invalidated. The kit says so rather than
// pretending it did something.
func TestInvalidateSkipsAComponentWithNoRestartScript(t *testing.T) {
	d, m, calls := invalidationOrigin(t)
	d.Components["router"] = &config.Component{
		Name: "router", Kind: config.KindConfigure, Program: "magpie",
		Invalidates: []string{"t3"},
	}
	d.Components["t3"] = &config.Component{Name: "t3", Kind: config.KindInstall}

	mc, err := newCtx(d, "box", m)
	if err != nil {
		t.Fatal(err)
	}
	if err := invalidate(mc, d.Components["router"], true, "/tmp/stratum-test", installedLock("t3")); err != nil {
		t.Fatal(err)
	}
	if got := callsFile(t, calls); got != "" {
		t.Fatalf("calls = %q, want nothing to run", got)
	}
}

// TestInvalidateSkipsAComponentThatIsNotInstalled: a component that is
// not on the machine has no daemon to restart. Running its restart script
// anyway would fail the apply over software that was never installed.
func TestInvalidateSkipsAComponentThatIsNotInstalled(t *testing.T) {
	d, m, calls := invalidationOrigin(t)
	d.Components["router"] = &config.Component{
		Name: "router", Kind: config.KindConfigure, Program: "magpie",
		Invalidates: []string{"t3"},
	}
	d.Components["t3"] = &config.Component{
		Name: "t3", Kind: config.KindInstall, Restart: "restart.sh",
	}
	writeComponent(t, d, "t3", map[string]string{
		"restart.sh": "#!/usr/bin/env bash\necho restarted\n",
	})

	mc, err := newCtx(d, "box", m)
	if err != nil {
		t.Fatal(err)
	}
	// The lockfile records only the router; t3 was never installed here.
	if err := invalidate(mc, d.Components["router"], true, "/tmp/stratum-test", installedLock("router")); err != nil {
		t.Fatal(err)
	}
	if got := callsFile(t, calls); got != "" {
		t.Fatalf("calls = %q, want nothing to run", got)
	}
}

// TestInvalidateSkipsAnUnknownTarget: a component that was removed between
// the validate and the apply is not an error. The invalidation is about a
// running daemon, and there is none.
func TestInvalidateSkipsAnUnknownTarget(t *testing.T) {
	d, m, calls := invalidationOrigin(t)
	d.Components["router"] = &config.Component{
		Name: "router", Kind: config.KindConfigure, Program: "magpie",
		Invalidates: []string{"gone"},
	}

	mc, err := newCtx(d, "box", m)
	if err != nil {
		t.Fatal(err)
	}
	if err := invalidate(mc, d.Components["router"], true, "/tmp/stratum-test", installedLock("router")); err != nil {
		t.Fatalf("an unknown invalidation target must not fail the apply: %v", err)
	}
	if got := callsFile(t, calls); got != "" {
		t.Fatalf("calls = %q, want nothing to run", got)
	}
}

// failingRestartOrigin builds a Doc whose fake origin runs every command
// against a real directory, so the change marker and the restart script
// behave as they do on a machine.
//
// The fake records every component script it ran, in order, so a test can
// prove that a later apply retried the restart.
//
// setRestartExit rewrites the restarted component's restart.sh so it exits
// with the given code, which is how a test turns a working restart into a
// failing one.
func failingRestartOrigin(t *testing.T) (*config.Doc, config.Machine, string) {
	t.Helper()
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "origins", "fake")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	script := `#!/usr/bin/env bash
case "$1" in
  exists) exit 0 ;;
  exec)
    # The kit calls: exec <machine> -- <argv>. <argv> is either
    # "bash --noprofile --norc -p -c <command>" or, for a shell-parsed
    # origin, "LD_PRELOAD= BASH_ENV= ENV= exec bash --noprofile --norc
    # -p -c <command>". Drop the verb, the machine name, the "--", the
    # env-clearing prefix and the inner exec, then run the rest.
    shift 2
    [ "$1" = "--" ] && shift
    while [ "$1" = "LD_PRELOAD=" ] || [ "$1" = "BASH_ENV=" ] || [ "$1" = "ENV=" ]; do shift; done
    [ "$1" = "exec" ] && shift
    "$@"
    exit $?
    ;;
  push)
    # The kit calls: push <machine> <local> <remote>.
    cp "$3" "$4" 2>/dev/null || true
    ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(pluginDir, "origin.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"origins":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	instance := "work1"
	d := &config.Doc{
		Dir: dir,
		Config: &config.Config{
			Origins:  map[string]config.Origin{instance: {Type: "fake"}},
			Machines: map[string]config.Machine{"box": {Origin: &instance}},
		},
		Origins: map[string]*config.OriginPlugin{
			"fake": {Name: "fake", Verbs: []string{"exists", "exec", "push"}},
		},
		Components: map[string]*config.Component{
			"t3": {Name: "t3", Kind: config.KindInstall, Install: "install.sh",
				Runtime: "bare", Restart: "restart.sh"},
			// The mutator is an install component with a config, so its
			// config hash decides whether the next apply skips it. A
			// configure component always re-runs and could never be
			// skipped, so the failure could never be lost.
			"router": {Name: "router", Kind: config.KindInstall, Install: "install.sh",
				Runtime: "bare", Invalidates: []string{"t3"},
				Config: map[string]any{"group": "one"}},
		},
	}
	// The router marks the run as changed, so the invalidation runs.
	routerDir := filepath.Join(dir, "components", "router")
	if err := os.MkdirAll(routerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	router := "#!/usr/bin/env bash\necho router >> \"$CALLS\"\n: > \"$STRATUM_CHANGE_MARKER\"\n"
	if err := os.WriteFile(filepath.Join(routerDir, "install.sh"), []byte(router), 0o755); err != nil {
		t.Fatal(err)
	}
	t3Dir := filepath.Join(dir, "components", "t3")
	if err := os.MkdirAll(t3Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(t3Dir, "install.sh"), []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	restartPath := filepath.Join(t3Dir, "restart.sh")
	if err := os.WriteFile(restartPath, []byte("#!/usr/bin/env bash\necho restart >> \"$CALLS\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CALLS", calls)

	m := config.Machine{Origin: &instance}
	return d, m, calls
}

// setRestartExit rewrites the restarted component's restart.sh so it exits
// with the given code.
func setRestartExit(t *testing.T, d *config.Doc, code int) {
	t.Helper()
	path := filepath.Join(d.PluginDir("components", "t3"), "restart.sh")
	body := fmt.Sprintf("#!/usr/bin/env bash\necho restart >> \"$CALLS\"\nexit %d\n", code)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestAFailedInvalidationIsRetriedOnTheNextApply: a restart that failed
// must be retried by the next apply.
//
// The failure happens after the mutating component's own change landed.
// If the component were recorded as applied anyway, the next apply would
// skip it - its config hash would still match - and never retry the
// restart, leaving the daemon stale for good.
func TestAFailedInvalidationIsRetriedOnTheNextApply(t *testing.T) {
	d, m, calls := failingRestartOrigin(t)
	steps := []plan.Step{
		{Kind: plan.KindComponent, Target: "t3"},
		{Kind: plan.KindComponent, Target: "router"},
	}

	// The first apply succeeds and records both components.
	if err := applyMachine(d, "box", m, steps, Options{}); err != nil {
		t.Fatalf("the first apply failed: %v", err)
	}
	lock, err := lockfile.Load(d.Dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if lock == nil || !lock.Has("router") {
		t.Fatal("the first apply did not record the router as applied")
	}

	// The second apply's restart fails. The router's config is
	// unchanged, so only the force flag makes it run again - which is
	// the realistic case: an operator re-runs the failed apply.
	setRestartExit(t, d, 3)
	if err := applyMachine(d, "box", m, steps, Options{Force: true}); err == nil {
		t.Fatal("the apply succeeded although the restart failed")
	}
	before := strings.Count(callsFile(t, calls), "restart")

	// The third apply must attempt the restart again. The lockfile must
	// not claim the router is applied, or the router would be skipped
	// (its config hash still matches) and the invalidation would never
	// run again.
	if err := applyMachine(d, "box", m, steps, Options{}); err == nil {
		t.Fatal("the third apply succeeded although the restart still failed")
	}
	if got := strings.Count(callsFile(t, calls), "restart"); got <= before {
		t.Fatalf("restart attempts = %d, want more than %d: the failed restart was not retried", got, before)
	}
}
