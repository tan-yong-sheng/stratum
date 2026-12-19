package apply

import (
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
	writeFakeOrigin(t, dir)
	calls := filepath.Join(dir, "calls")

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
	t.Setenv("CALLS", calls)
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
