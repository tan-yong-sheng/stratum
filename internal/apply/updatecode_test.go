package apply

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/lockfile"
)

// updateCodeFixture writes a config directory with one component that has
// both an install script and an update script.
func updateCodeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, body string) {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("config.toml", `
[kit]
version = 1
default_runtime = "bare"

[machines.box]
address = "box@example.com"
components = ["pi"]
`)
	write("components/pi/component.toml", `
name = "pi"
version = "1.0.0"
min_kit_version = 1
kind = "agent"
runtime = "bare"
install_version = "latest"
install = "install.sh"
update = "update.sh"
`)
	write("components/pi/install.sh", "#!/usr/bin/env bash\necho installing\n")
	write("components/pi/update.sh", "#!/usr/bin/env bash\necho updating\n")
	for _, axis := range []string{"origins", "components", "clients"} {
		if err := os.MkdirAll(filepath.Join(dir, axis, "placeholder"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A successful update must record the update code it ran. Without that,
// the drift check keeps reporting the host as behind the kit on every run,
// even though the update landed.
func TestRecordUpdatedRecordsTheUpdateCode(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	hashes := d.ComponentCodeHashes(c)
	if hashes.Update == "" {
		t.Fatal("update digest is empty for a component with an update script")
	}

	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{
		"pi": {
			Component:       "pi",
			Kind:            c.Kind,
			InstallCodeHash: hashes.Install,
			UpdateCodeHash:  "an-older-update-digest",
		},
	}}
	recordUpdated(lock, c, hashes.Update)

	rec, ok := lock.Components["pi"]
	if !ok {
		t.Fatal("the record is gone")
	}
	if rec.UpdateCodeHash != hashes.Update {
		t.Fatalf("update digest = %q, want %q", rec.UpdateCodeHash, hashes.Update)
	}
	// The install code did not change: an update does not re-install.
	if rec.InstallCodeHash != hashes.Install {
		t.Fatalf("install digest = %q, want it unchanged at %q", rec.InstallCodeHash, hashes.Install)
	}
}

// A component that was never applied has no record to update: the update
// script's own probe gate is what proves it is installed, and the lockfile
// is not the place to invent an install record.
func TestRecordUpdatedIgnoresAComponentWithNoRecord(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{}}
	recordUpdated(lock, c, d.ComponentCodeHashes(c).Update)
	if len(lock.Components) != 0 {
		t.Fatalf("components = %+v, want no record invented", lock.Components)
	}
}

// The update must not restamp applied_at. That field says when the
// INSTALL landed, and an update does not install anything; a fresh stamp
// would claim the component was installed just now.
func TestRecordUpdatedKeepsTheAppliedAt(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{
		"pi": {
			Component: "pi",
			Kind:      c.Kind,
			AppliedAt: "2026-01-01T00:00:00Z",
		},
	}}
	recordUpdated(lock, c, d.ComponentCodeHashes(c).Update)

	rec := lock.Components["pi"]
	if rec.AppliedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("applied_at = %q, want it unchanged", rec.AppliedAt)
	}
}

// Apply must not advance the UPDATE digest. Apply did not run the update
// script, so recording the current update digest would claim the host runs
// update code it never ran.
//
// This matters when both scripts change: the drift check asks for
// `stratum apply` first, and if apply also stamped the new update digest
// then the update that still has to run would look done.
func TestRecordAppliedKeepsThePriorUpdateDigest(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	hashes := d.ComponentCodeHashes(c)

	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{
		"pi": {
			Component:       "pi",
			Kind:            c.Kind,
			ConfigHash:      "old",
			InstallCodeHash: "old-install",
			UpdateCodeHash:  "old-update",
		},
	}}
	mc := &ctx{d: d, name: "box"}
	installHash := hashes.Install
	recordApplied(mc, lock, c, installHash)

	rec := lock.Components["pi"]
	if rec.UpdateCodeHash != "old-update" {
		t.Fatalf("update digest = %q, want the prior %q: apply did not run the update script",
			rec.UpdateCodeHash, "old-update")
	}
	if rec.InstallCodeHash != hashes.Install {
		t.Fatalf("install digest = %q, want %q", rec.InstallCodeHash, hashes.Install)
	}
}

// A component that was NEVER applied is installed fresh, so the host runs
// the kit's current code. Recording the current update digest is the
// honest thing there.
func TestRecordAppliedRecordsTheCurrentUpdateDigestOnAFirstApply(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	hashes := d.ComponentCodeHashes(c)

	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{}}
	mc := &ctx{d: d, name: "box"}
	installHash := hashes.Install
	recordApplied(mc, lock, c, installHash)

	rec := lock.Components["pi"]
	if rec.UpdateCodeHash != hashes.Update {
		t.Fatalf("update digest = %q, want %q on a first apply", rec.UpdateCodeHash, hashes.Update)
	}
}

// A skipped update must not advance the update digest. The probe gate can
// skip a component - the host does not have it installed - and then no
// update code ran at all. Recording the digest anyway would hide the
// update drift that is still owed.
//
// The test drives updateComponents, not updateComponent: the digest is
// recorded by the loop that ran the update, so a test of the script alone
// would stay green even if the loop recorded the digest for an update that
// never ran.
func TestUpdateSkippedByTheProbeDoesNotAdvanceTheUpdateDigest(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	c.Probe = "probe.sh"

	// An origin script whose probe always fails, so the update is skipped.
	script := filepath.Join(t.TempDir(), "origin.sh")
	body := `#!/usr/bin/env bash
if [ "$1" = "exec" ]; then
  # The probe: fail, so the component is skipped.
  exit 1
fi
exit 0
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{
		"pi": {
			Component:       "pi",
			Kind:            c.Kind,
			InstallCodeHash: "an-install-digest",
			UpdateCodeHash:  "an-older-update-digest",
		},
	}}
	mc := &ctx{d: d, name: "box", script: script, env: map[string]string{}}
	if err := updateComponents(mc, []*config.Component{c}, lock,
		t.TempDir(), t.TempDir(), updateComponent); err != nil {
		t.Fatal(err)
	}
	if got := lock.Components["pi"].UpdateCodeHash; got != "an-older-update-digest" {
		t.Fatalf("update digest = %q, want the prior %q: the probe gate skipped the update, so no update code ran",
			got, "an-older-update-digest")
	}
}

// A component whose update failed must not take the digests of the
// components that already updated with it. Those updates really ran on the
// host, so throwing their digests away would make the next run update them
// a second time - and would report the host as behind the kit for code it
// already runs.
func TestAFailedUpdateKeepsTheDigestsOfTheUpdatesThatSucceeded(t *testing.T) {
	dir := updateCodeFixture(t)
	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	hashes := d.ComponentCodeHashes(c)

	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{
		"pi": {
			Component:       "pi",
			Kind:            c.Kind,
			InstallCodeHash: hashes.Install,
			UpdateCodeHash:  "an-older-update-digest",
		},
	}}
	mc := &ctx{d: d, name: "box"}

	// The first component updates and succeeds; the second fails.
	ran := false
	runner := func(_ *ctx, c *config.Component, _, _ string) (bool, error) {
		if c.Name == "pi" {
			ran = true
			return true, nil
		}
		return false, errors.New("update script failed")
	}

	comps := []*config.Component{c, {Name: "other", Kind: config.KindAgent}}
	err = updateComponents(mc, comps, lock, t.TempDir(), t.TempDir(), runner)
	if err == nil {
		t.Fatal("updateComponents succeeded; want the failure to be reported")
	}
	if !ran {
		t.Fatal("the first component did not update")
	}

	// The successful update is recorded on disk, even though the run
	// failed afterwards.
	written, err := lockfile.Load(dir, "box")
	if err != nil {
		t.Fatal(err)
	}
	if written == nil {
		t.Fatal("the lockfile was not written")
	}
	rec, ok := written.Components["pi"]
	if !ok {
		t.Fatalf("the lockfile has no record for pi; have %v", written.Components)
	}
	if rec.UpdateCodeHash != hashes.Update {
		t.Fatalf("update digest = %q, want %q: the update really ran", rec.UpdateCodeHash, hashes.Update)
	}
}

// An update whose script ran but whose post-update probe failed must not
// advance the digest. The script really ran, but the component is not
// healthy, and the error is what the operator acts on; recording the
// digest would claim the host is up to date while the probe says it is
// not. The next update retries the script.
func TestUpdateThatFailsItsPostProbeDoesNotAdvanceTheDigest(t *testing.T) {
	dir := updateCodeFixture(t)

	// The probe passes on the first call (the pre-update gate) and fails
	// on the second (the post-update check), so the update script runs
	// and then the component is reported unhealthy.
	probeCount := filepath.Join(t.TempDir(), "probe-count")
	probe := "#!/usr/bin/env bash\n" +
		"n=$(cat \"$PROBE_COUNT\" 2>/dev/null || echo 0)\n" +
		"n=$((n+1))\n" +
		"echo \"$n\" > \"$PROBE_COUNT\"\n" +
		"if [ \"$n\" -ge 2 ]; then exit 1; fi\n" +
		"exit 0\n"
	probePath := filepath.Join(dir, "components", "pi", "probe.sh")
	if err := os.WriteFile(probePath, []byte(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	// update.sh records that it ran, so the test can prove the script
	// executed even though the digest must not move.
	ranMarker := filepath.Join(t.TempDir(), "ran")
	updatePath := filepath.Join(dir, "components", "pi", "update.sh")
	if err := os.WriteFile(updatePath,
		[]byte("#!/usr/bin/env bash\necho ran >> \"$UPDATE_RAN\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	d, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Components["pi"]
	c.Probe = "bash " + probePath

	script := filepath.Join(t.TempDir(), "origin.sh")
	origin := `#!/usr/bin/env bash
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
    cp "$3" "$4" 2>/dev/null || true
    ;;
esac
exit 0
`
	if err := os.WriteFile(script, []byte(origin), 0o755); err != nil {
		t.Fatal(err)
	}

	mc := &ctx{d: d, name: "box", script: script, env: map[string]string{
		"PROBE_COUNT": probeCount,
		"UPDATE_RAN":  ranMarker,
	}}
	lock := &lockfile.Lock{Machine: "box", Components: map[string]lockfile.Record{
		"pi": {Component: "pi", Kind: c.Kind, UpdateCodeHash: "prior-update-digest"},
	}}

	err = updateComponents(mc, []*config.Component{c}, lock,
		t.TempDir(), t.TempDir(), updateComponent)
	if err == nil {
		t.Fatal("updateComponents succeeded; want the post-update probe failure")
	}
	if !strings.Contains(err.Error(), "post-update probe") {
		t.Fatalf("error = %v, want the post-update probe failure", err)
	}

	ran, rerr := os.ReadFile(ranMarker)
	if rerr != nil || string(ran) != "ran\n" {
		t.Fatalf("update.sh did not run (marker = %q, err = %v)", ran, rerr)
	}
	if got := lock.Components["pi"].UpdateCodeHash; got != "prior-update-digest" {
		t.Fatalf("update digest = %q, want the prior %q: the probe failed after the script ran",
			got, "prior-update-digest")
	}
}
