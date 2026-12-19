package plugin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// magpie-routing converges magpie's providers, groups and their order. These
// tests run the component's real install.sh / uninstall.sh against a fake
// magpie CLI and a temp HOME, so the contract - create, stay idempotent,
// never clobber a foreign entry, remove only what it owns - is enforced by
// converge.py itself.

const magpieRoutingComponentDir = "../../config/components/magpie-routing"

// magpieRoutingFixture is a fake magpie CLI plus the HOME it keeps its
// providers.json in. The fake records every invocation and keeps the same
// JSON shape magpie writes - including magpie's alias canonicalisation
// (routing=smart is stored as no routing at all) - so converge.py's
// comparisons see real state.
type magpieRoutingFixture struct {
	dir    string
	comp   string
	bin    string
	home   string
	log    string
	config string
}

func newMagpieRoutingFixture(t *testing.T) *magpieRoutingFixture {
	t.Helper()
	// The fake magpie is a python3 script and install.sh hands off to
	// the Python-backed component; skip the whole suite when python3 is
	// missing rather than only the fixture-presence test.
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required by the component")
	}
	f := &magpieRoutingFixture{dir: t.TempDir()}
	f.bin = filepath.Join(f.dir, "bin")
	f.home = filepath.Join(f.dir, "home")
	f.log = filepath.Join(f.dir, "calls.log")
	f.config = filepath.Join(f.home, ".config", "magpie")
	if err := os.MkdirAll(f.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.config, 0o755); err != nil {
		t.Fatal(err)
	}

	comp, err := filepath.Abs(magpieRoutingComponentDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(comp, "install.sh")); err != nil {
		t.Skipf("the magpie-routing component is not present: %v", err)
	}
	f.comp = comp

	fake := `#!/usr/bin/env python3
import json, os, sys

LOG = os.environ["MAGPIE_FAKE_LOG"]
XDG = os.environ.get("XDG_CONFIG_HOME", "")
base = XDG if XDG.startswith("/") else os.path.join(os.environ["HOME"], ".config")
PATH = os.path.join(base, "magpie", "providers.json")
PRESETS = {"anthropic", "openai", "google", "gemini", "deepseek", "xai", "ollama"}

PROVIDER_FIELDS = {
    "name": ("name", "str"), "url": ("chat", "str"), "chat": ("chat", "str"),
    "openai": ("chat", "str"), "responses": ("responses", "str"),
    "anthropic": ("anthropic", "str"), "gemini": ("gemini", "str"),
    "decide": ("decide", "str"), "catalog": ("catalog", "str"),
    "website": ("website", "str"), "icon": ("icon", "str"),
    "keys": ("keysUrl", "str"), "models.url": ("modelsURL", "str"),
    "media.url": ("mediaURL", "str"), "media.api": ("mediaAPI", "str"),
    "balance": ("balanceURL", "str"), "balance.path": ("balancePath", "str"),
    "balance.method": ("balanceMethod", "str"),
    "family": ("family", "str"), "tag": ("family", "str"),
    "models": ("models", "list"),
}

ROUTING = {"smart": "", "default": "", "auto": "", "order": "order",
           "rotate": "rotate", "usage": "usage", "pace": "pace",
           "weight": "weight", "free": "free", "fast": "fast", "cheap": "cheap",
           "drain": "drain", "pace-drain": "pace-drain", "expiring": "expiring",
           "free-cheap": "free-cheap", "free-cheapest": "free-cheapest",
           "fit": "fit", "manual": "manual"}
STAYS = {"auto": "", "default": "", "session": "session", "turn": "turn",
         "off": "off", "none": "off", "never": "off", "strict": "strict"}
EFFORT = {"auto": "auto", "jev": "auto", "agent": "", "off": ""}
GROUP_MAP = {"routing": "routing", "strategy": "routing",
             "stays": "affinity", "stay": "affinity", "affinity": "affinity",
             "pick": "pick", "use": "pick", "review": "review",
             "family": "family", "tag": "family",
             "note": "note", "description": "note", "desc": "note",
             "remark": "note", "effort": "effort", "reasoning": "effort",
             "speed": "speed", "context": "context", "compact": "compact",
             "compact-at": "compact", "output": "output",
             "max-output": "output", "levels": "levels", "level": "levels",
             "fast": "fast", "ultra": "ultra", "standard": "standard"}


def load():
    try:
        with open(PATH) as fh:
            return json.load(fh)
    except Exception:
        return {"providers": [], "groups": []}


def save(d):
    os.makedirs(os.path.dirname(PATH), exist_ok=True)
    with open(PATH, "w") as fh:
        json.dump(d, fh, indent=2)
        fh.write("\n")


def as_list(v):
    if isinstance(v, str):
        return [p.strip() for p in v.split(",") if p.strip()]
    return [str(x) for x in v]


def pairs_of(args):
    out = []
    for kv in args:
        if "=" not in kv:
            continue
        k, v = kv.split("=", 1)
        out.append((k.strip(), v.strip()))
    return out


def tokens(v):
    t = v.lower().replace("_", "")
    mul = 1.0
    if t.endswith("k"):
        mul, t = 1e3, t[:-1]
    elif t.endswith("m"):
        mul, t = 1e6, t[:-1]
    try:
        n = float(t) * mul
    except ValueError:
        return v
    return int(n) if n >= 0 else v


def context(v):
    t = v.lower()
    if t in ("", "default", "off", "largest", "max"):
        return 0
    if t in ("smallest", "min"):
        return -1
    return tokens(v)


def put(d, key, value):
    # magpie's json omits empty strings and zero numbers.
    if value == "" or value == 0:
        d.pop(key, None)
    else:
        d[key] = value


def apply_provider(p, pairs):
    for k, v in pairs:
        if k == "id":
            p["id"] = v.lower()
            continue
        if k.startswith("header."):
            p.setdefault("headers", {})[k[len("header."):]] = v
            continue
        if k in ("routing", "strategy"):
            put(p, "routing", ROUTING.get(v.lower(), v.lower()))
            continue
        spec = PROVIDER_FIELDS.get(k)
        if spec is None:
            p[k] = v
            continue
        jk, kind = spec
        p[jk] = as_list(v) if kind == "list" else v
    return p


def apply_group(g, pairs):
    for k, v in pairs:
        if k == "id":
            g["id"] = v.lower()
            continue
        if k in ("models", "members", "model"):
            g["members"] = as_list(v)
            continue
        if k == "name":
            g["name"] = v
            continue
        jk = GROUP_MAP.get(k, k)
        if jk == "routing":
            put(g, "routing", ROUTING.get(v.lower(), v.lower()))
        elif jk == "affinity":
            put(g, "affinity", STAYS.get(v.lower(), v.lower()))
        elif jk == "effort":
            put(g, "effort", EFFORT.get(v.lower(), v.lower()))
        elif jk == "context":
            put(g, "context", context(v))
        elif jk in ("compact", "output"):
            put(g, jk, 0 if v.lower() in ("", "default", "off") else tokens(v))
        else:
            g[jk] = v
    return g


def find(lst, ref):
    ref = ref.lower()
    for e in lst:
        if str(e.get("id", "")).lower() == ref:
            return e
    return None


def main():
    args = sys.argv[1:]
    with open(LOG, "a") as fh:
        fh.write("magpie " + " ".join(args) + "\n")
    if not args:
        sys.exit(2)
    d = load()
    if args[0] == "provider":
        sub, rest = args[1], args[2:]
        if sub == "add":
            first, pairs = rest[0], pairs_of(rest[1:])
            p = {"id": first.lower(), "name": first}
            if first in PRESETS:
                p["preset"] = first
            apply_provider(p, pairs)
            if find(d["providers"], p["id"]):
                print("magpie: already added")
                sys.exit(1)
            d["providers"].append(p)
            save(d)
            print("ok added", p["id"])
            return
        if sub == "set":
            ref, pairs = rest[0], pairs_of(rest[1:])
            p = find(d["providers"], ref)
            if not p:
                print('magpie: no provider "%s"' % ref, file=sys.stderr)
                sys.exit(1)
            apply_provider(p, pairs)
            save(d)
            print("ok set", p["id"])
            return
        if sub == "rm":
            ref = rest[0]
            p = find(d["providers"], ref)
            if not p:
                print('magpie: no provider "%s"' % ref, file=sys.stderr)
                sys.exit(1)
            d["providers"] = [e for e in d["providers"] if e is not p]
            save(d)
            print("ok rm", ref)
            return
    if args[0] == "group":
        sub, rest = args[1], args[2:]
        if sub == "add":
            name, pairs = rest[0], pairs_of(rest[1:])
            g = {"id": name.lower().replace(" ", "-"), "name": name, "members": []}
            apply_group(g, pairs)
            if find(d["groups"], g["id"]):
                print("magpie: there is a group %s already" % g["id"], file=sys.stderr)
                sys.exit(1)
            d["groups"].append(g)
            save(d)
            print("ok added", g["id"])
            return
        if sub == "set":
            ref, pairs = rest[0], pairs_of(rest[1:])
            g = find(d["groups"], ref)
            if not g:
                print('magpie: no group "%s"' % ref, file=sys.stderr)
                sys.exit(1)
            apply_group(g, pairs)
            save(d)
            print("ok set", g["id"])
            return
        if sub == "rm":
            ref = rest[0]
            g = find(d["groups"], ref)
            if not g:
                print('magpie: no group "%s"' % ref, file=sys.stderr)
                sys.exit(1)
            d["groups"] = [e for e in d["groups"] if e is not g]
            save(d)
            print("ok rm", ref)
            return
        if sub == "restore":
            print("ok restore", rest[0])
            return
    print("fake magpie: unhandled", args, file=sys.stderr)
    sys.exit(2)


main()
`
	path := filepath.Join(f.bin, "magpie")
	if err := os.WriteFile(path, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// seed writes magpie's providers.json directly, the way a machine that
// already uses magpie would have it.
func (f *magpieRoutingFixture) seed(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.config, "providers.json"),
		[]byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
}

// run executes install.sh or uninstall.sh with the fixture's environment.
// settings are the STRATUM_COMPONENT_* pairs the kit would pass.
func (f *magpieRoutingFixture) run(t *testing.T, script string, settings map[string]string) (string, string, error) {
	t.Helper()
	env := []string{
		"HOME=" + f.home,
		"PATH=" + f.bin + ":" + os.Getenv("PATH"),
		"MAGPIE_FAKE_LOG=" + f.log,
	}
	for k, v := range settings {
		env = append(env, "STRATUM_COMPONENT_"+k+"="+v)
	}
	cmd := exec.Command("bash", filepath.Join(f.comp, script))
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (f *magpieRoutingFixture) install(t *testing.T, settings map[string]string) (string, string, error) {
	t.Helper()
	return f.run(t, "install.sh", settings)
}

func (f *magpieRoutingFixture) uninstall(t *testing.T, purge bool) (string, string, error) {
	t.Helper()
	env := []string{
		"HOME=" + f.home,
		"PATH=" + f.bin + ":" + os.Getenv("PATH"),
		"MAGPIE_FAKE_LOG=" + f.log,
	}
	if purge {
		env = append(env, "STRATUM_PURGE=1")
	}
	cmd := exec.Command("bash", filepath.Join(f.comp, "uninstall.sh"))
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// state reads magpie's providers.json as the component sees it.
func (f *magpieRoutingFixture) state(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.config, "providers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func listOf(t *testing.T, state map[string]any, key string) []any {
	t.Helper()
	value, _ := state[key].([]any)
	return value
}

func findByID(t *testing.T, state map[string]any, key, id string) map[string]any {
	t.Helper()
	for _, item := range listOf(t, state, key) {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if entry["id"] == id {
			return entry
		}
	}
	return nil
}

func idsOf(t *testing.T, state map[string]any, key string) []string {
	t.Helper()
	var out []string
	for _, item := range listOf(t, state, key) {
		if entry, ok := item.(map[string]any); ok {
			if id, ok := entry["id"].(string); ok {
				out = append(out, id)
			}
		}
	}
	return out
}

func (f *magpieRoutingFixture) calls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func (f *magpieRoutingFixture) resetCalls(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(f.log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
