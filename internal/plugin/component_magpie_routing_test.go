package plugin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The magpie-routing fixture harness lives in
// component_magpie_routing_fixture_test.go; the cases are here. Split so
// each file stays under the kit's shipped-file token budget.

const foreignSeed = `{
  "providers": [
    {"id": "foreign", "name": "Foreign", "key": "", "chat": "https://foreign.example.com", "models": ["fm"]},
    {"id": "legacy", "name": "Legacy", "key": "", "chat": "http://127.0.0.1:9", "models": ["lm"]}
  ],
  "groups": [
    {"id": "foreign-group", "name": "Foreign Group", "members": ["foreign/fm"]},
    {"id": "old-group", "name": "Old", "members": ["legacy/lm"]}
  ],
  "searches": {"keep": true},
  "customField": {"a": 1}
}`

// routingSettings declares aliases on purpose (routing=smart, stays=auto,
// effort=agent, context=largest): magpie stores their canonical form, so a
// component that compared the typed word would never converge.
func routingSettings() map[string]string {
	return map[string]string{
		"PROVIDERS":      `{"relay":{"kind":"custom","name":"Relay","url":"http://127.0.0.1:8080","models":["m1","m2"],"routing":"smart","family":"test"}}`,
		"GROUPS":         `{"coding":{"name":"Coding","members":["relay/m1"],"routing":"smart","stays":"auto","effort":"agent","context":"largest","note":"fleet"}}`,
		"ORDER":          "relay",
		"GROUP_ORDER":    "coding",
		"REMOVED":        "legacy",
		"REMOVED_GROUPS": "old-group",
	}
}

func TestMagpieRoutingFixtureIsPresent(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	if _, _, err := f.install(t, map[string]string{}); err != nil {
		t.Fatalf("install with an empty config failed: %v", err)
	}
}

func TestMagpieRoutingConvergesProvidersGroupsAndOrder(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)

	out, stderr, err := f.install(t, routingSettings())
	if err != nil {
		t.Fatalf("install failed: %v\nstdout=%s\nstderr=%s", err, out, stderr)
	}

	state := f.state(t)

	relay := findByID(t, state, "providers", "relay")
	if relay == nil {
		t.Fatalf("provider relay was not created: %v", idsOf(t, state, "providers"))
	}
	if relay["name"] != "Relay" || relay["chat"] != "http://127.0.0.1:8080" {
		t.Fatalf("provider relay fields = %v", relay)
	}
	if relay["models"] == nil {
		t.Fatalf("provider relay has no models: %v", relay)
	}
	if relay["family"] != "test" {
		t.Fatalf("provider relay family = %v", relay)
	}
	// routing=smart is magpie's default, so it is stored as no routing.
	if _, ok := relay["routing"]; ok {
		t.Fatalf("provider relay kept the routing alias: %v", relay)
	}

	if findByID(t, state, "providers", "foreign") == nil {
		t.Fatal("the unconfigured foreign provider was removed")
	}
	if findByID(t, state, "providers", "legacy") != nil {
		t.Fatal("the explicitly removed provider legacy is still present")
	}

	coding := findByID(t, state, "groups", "coding")
	if coding == nil {
		t.Fatalf("group coding was not created: %v", idsOf(t, state, "groups"))
	}
	if coding["note"] != "fleet" {
		t.Fatalf("group coding note = %v", coding)
	}
	members, _ := coding["members"].([]any)
	if len(members) != 1 || members[0] != "relay/m1" {
		t.Fatalf("group coding members = %v", coding["members"])
	}
	// stays=auto, effort=agent, context=largest and routing=smart are all
	// magpie's defaults, so none of them is stored.
	for _, key := range []string{"affinity", "effort", "context", "routing"} {
		if _, ok := coding[key]; ok {
			t.Fatalf("group coding kept the %s alias: %v", key, coding)
		}
	}

	if findByID(t, state, "groups", "foreign-group") == nil {
		t.Fatal("the unconfigured foreign group was removed")
	}
	if findByID(t, state, "groups", "old-group") != nil {
		t.Fatal("the explicitly removed group old-group is still present")
	}

	if got := listOf(t, state, "order"); len(got) != 2 || got[0] != "relay" || got[1] != "foreign" {
		t.Fatalf("order = %v, want [relay foreign]", got)
	}
	if got := listOf(t, state, "groupOrder"); len(got) != 2 || got[0] != "coding" || got[1] != "foreign-group" {
		t.Fatalf("groupOrder = %v, want [coding foreign-group]", got)
	}

	// Everything magpie or the operator owns and this component does not
	// name survives untouched: compare values, not just key presence.
	for key, want := range map[string]string{
		"searches":    `{"keep":true}`,
		"customField": `{"a":1}`,
	} {
		got, err := json.Marshal(state[key])
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s = %s, want %s", key, got, want)
		}
	}

	calls := f.calls(t)
	if len(calls) == 0 {
		t.Fatal("the fake magpie recorded no calls")
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{"provider add", "group add", "provider rm legacy", "group rm old-group"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("calls do not contain %q:\n%s", want, joined)
		}
	}
}

func TestMagpieRoutingSecondRunIsANoOp(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)
	settings := routingSettings()

	if _, _, err := f.install(t, settings); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(f.config, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.resetCalls(t)

	out, stderr, err := f.install(t, settings)
	if err != nil {
		t.Fatalf("second install failed: %v\nstdout=%s\nstderr=%s", err, out, stderr)
	}
	after, err := os.ReadFile(filepath.Join(f.config, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("the second install rewrote providers.json")
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("the second install called magpie %d time(s):\n%s", len(calls), strings.Join(calls, "\n"))
	}
}

func TestMagpieRoutingSetOnlySendsDifferingFields(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)

	if _, _, err := f.install(t, routingSettings()); err != nil {
		t.Fatal(err)
	}
	f.resetCalls(t)

	changed := map[string]string{
		"PROVIDERS":      `{"relay":{"kind":"custom","name":"Relay","url":"http://127.0.0.1:8080","models":["m1","m2"],"routing":"order","family":"test"}}`,
		"GROUPS":         `{"coding":{"name":"Coding","members":["relay/m1","relay/m2"],"routing":"smart","stays":"auto","effort":"agent","context":"largest","note":"fleet"}}`,
		"ORDER":          "relay",
		"GROUP_ORDER":    "coding",
		"REMOVED":        "",
		"REMOVED_GROUPS": "",
	}
	if _, _, err := f.install(t, changed); err != nil {
		t.Fatal(err)
	}

	calls := f.calls(t)
	if len(calls) != 2 {
		t.Fatalf("expected exactly two magpie calls, got %d:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	if calls[0] != "magpie provider set relay routing=order" {
		t.Fatalf("provider call = %q", calls[0])
	}
	if calls[1] != "magpie group set coding members=relay/m1,relay/m2" {
		t.Fatalf("group call = %q", calls[1])
	}
}

func TestMagpieRoutingRejectsAKey(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)
	f.resetCalls(t)

	settings := map[string]string{
		"PROVIDERS": `{"relay":{"key":"sk-test","url":"http://127.0.0.1:8080"}}`,
		"GROUPS":    `{}`,
	}
	out, stderr, err := f.install(t, settings)
	if err == nil {
		t.Fatalf("install with a key succeeded: %s", out)
	}
	if !strings.Contains(stderr, "does not manage secrets") {
		t.Fatalf("stderr does not explain the refusal: %q", stderr)
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("magpie was called despite the refusal:\n%s", strings.Join(calls, "\n"))
	}
	assertNoOwnedRecord(t, f)
}

func TestMagpieRoutingRejectsFallback(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)
	f.resetCalls(t)

	settings := map[string]string{
		"PROVIDERS": `{"relay":{"url":"http://127.0.0.1:8080","fallback":["foreign/fm"]}}`,
		"GROUPS":    `{}`,
	}
	_, stderr, err := f.install(t, settings)
	if err == nil {
		t.Fatal("install with fallback succeeded")
	}
	if !strings.Contains(stderr, "magpie provider fallback") {
		t.Fatalf("stderr does not name the verb that accepts fallback: %q", stderr)
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("magpie was called despite the refusal:\n%s", strings.Join(calls, "\n"))
	}
	assertNoOwnedRecord(t, f)
}

// assertNoOwnedRecord checks that a refused install left no ownership
// record behind: nothing was converged, so the component owns nothing.
func assertNoOwnedRecord(t *testing.T, f *magpieRoutingFixture) {
	t.Helper()
	owned := filepath.Join(f.home, ".local", "state", "stratum", "magpie-routing", "owned.json")
	if _, err := os.Stat(owned); !os.IsNotExist(err) {
		t.Fatalf("refused install wrote an ownership record: %v", err)
	}
}

func TestMagpieRoutingMissingMagpie(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)

	// PATH holds only the helpers install.sh needs (python3 and dirname)
	// and no magpie, so the missing-CLI result does not depend on what the
	// host has installed: install.sh must fail before converge.py.
	bin := t.TempDir()
	for _, name := range []string{"python3", "dirname"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is required by the component: %v", name, err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", filepath.Join(f.comp, "install.sh"))
	cmd.Env = []string{
		"HOME=" + f.home,
		"PATH=" + bin,
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("install without magpie succeeded: %s", out)
	}
	if !strings.Contains(string(out), "magpie CLI not found") {
		t.Fatalf("output does not name the missing CLI: %q", out)
	}
}

func TestMagpieRoutingUninstallLeavesMagpieAlone(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)

	if _, _, err := f.install(t, routingSettings()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(f.config, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.resetCalls(t)

	out, stderr, err := f.uninstall(t, false)
	if err != nil {
		t.Fatalf("uninstall failed: %v\nstdout=%s\nstderr=%s", err, out, stderr)
	}
	after, err := os.ReadFile(filepath.Join(f.config, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("ordinary uninstall changed providers.json")
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("ordinary uninstall called magpie:\n%s", strings.Join(calls, "\n"))
	}

	// The ownership record survives, so a later purge still knows what this
	// component owns.
	if _, err := os.Stat(filepath.Join(f.home, ".local", "state", "stratum", "magpie-routing", "owned.json")); err != nil {
		t.Fatalf("ordinary uninstall dropped the ownership record: %v", err)
	}
}

func TestMagpieRoutingPurgeRemovesOnlyOwned(t *testing.T) {
	f := newMagpieRoutingFixture(t)
	f.seed(t, foreignSeed)

	if _, _, err := f.install(t, routingSettings()); err != nil {
		t.Fatal(err)
	}
	f.resetCalls(t)

	out, stderr, err := f.uninstall(t, true)
	if err != nil {
		t.Fatalf("purge uninstall failed: %v\nstdout=%s\nstderr=%s", err, out, stderr)
	}

	state := f.state(t)
	if findByID(t, state, "providers", "relay") != nil {
		t.Fatal("purge left the owned provider relay behind")
	}
	if findByID(t, state, "groups", "coding") != nil {
		t.Fatal("purge left the owned group coding behind")
	}
	if findByID(t, state, "providers", "foreign") == nil {
		t.Fatal("purge removed the foreign provider")
	}
	if findByID(t, state, "groups", "foreign-group") == nil {
		t.Fatal("purge removed the foreign group")
	}

	calls := strings.Join(f.calls(t), "\n")
	for _, want := range []string{"provider rm relay", "group rm coding"} {
		if !strings.Contains(calls, want) {
			t.Fatalf("calls do not contain %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "provider rm foreign") || strings.Contains(calls, "group rm foreign-group") {
		t.Fatalf("purge touched a provider or group it does not own:\n%s", calls)
	}

	if _, err := os.Stat(filepath.Join(f.home, ".local", "state", "stratum", "magpie-routing", "owned.json")); !os.IsNotExist(err) {
		t.Fatalf("purge left the ownership record behind: %v", err)
	}
}
