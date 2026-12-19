package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/plan"
)

// versionlessOrigin builds a Doc whose only component declares no version,
// with a fake origin that runs every command and lets the component
// scripts record what they did.
//
// A user plugin is loaded without the kit's schema validation, so it may
// omit `version`. The code digest must still be computable: the scripts
// decide what the host runs, with or without a version.
func versionlessOrigin(t *testing.T) (*config.Doc, config.Machine, string) {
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
		Components: map[string]*config.Component{
			"pi": {Name: "pi", Kind: config.KindInstall, Install: "install.sh", Runtime: "bare"},
		},
	}
	return d, config.Machine{Origin: &instance}, calls
}

// TestAVersionlessComponentIsSkippedWhenUnchanged: a component with no
// declared version has a code digest like any other, so an unchanged host
// is skipped. Without the digest the skip rule reads the component as
// permanently unknown and re-runs install.sh on every apply.
func TestAVersionlessComponentIsSkippedWhenUnchanged(t *testing.T) {
	d, m, calls := versionlessOrigin(t)
	writeComponent(t, d, "pi", map[string]string{
		"install.sh": "#!/usr/bin/env bash\necho install >> \"$CALLS\"\nexit 0\n",
	})
	steps := []plan.Step{{Kind: plan.KindComponent, Target: "pi"}}

	if err := applyMachine(d, "box", m, steps, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := callsFile(t, calls); strings.Count(got, "install") != 1 {
		t.Fatalf("first apply calls = %q, want install.sh to run once", got)
	}

	if err := applyMachine(d, "box", m, steps, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := callsFile(t, calls); strings.Count(got, "install") != 1 {
		t.Fatalf("second apply calls = %q, want install.sh to be skipped", got)
	}
}

// TestAVersionlessComponentRunsWhenItsCodeChanges: the digest is content,
// not version identity, so a changed script re-runs the component even
// though it declares no version.
func TestAVersionlessComponentRunsWhenItsCodeChanges(t *testing.T) {
	d, m, calls := versionlessOrigin(t)
	writeComponent(t, d, "pi", map[string]string{
		"install.sh": "#!/usr/bin/env bash\necho install-v1 >> \"$CALLS\"\nexit 0\n",
	})
	steps := []plan.Step{{Kind: plan.KindComponent, Target: "pi"}}

	if err := applyMachine(d, "box", m, steps, Options{}); err != nil {
		t.Fatal(err)
	}

	writeComponent(t, d, "pi", map[string]string{
		"install.sh": "#!/usr/bin/env bash\necho install-v2 >> \"$CALLS\"\nexit 0\n",
	})
	if err := applyMachine(d, "box", m, steps, Options{}); err != nil {
		t.Fatal(err)
	}

	got := callsFile(t, calls)
	if !strings.Contains(got, "install-v1") || !strings.Contains(got, "install-v2") {
		t.Fatalf("calls = %q, want both the first and the changed install to run", got)
	}
}
