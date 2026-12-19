// Package config loads the stratum fleet configuration directory.
//
// The fleet config directory holds state only:
//
//	config.toml        fleet config (machines, origins, secret sources)
//	auth.json          secret values (never committed)
//	locks/<host>.toml  what was applied to each machine (ADR-003)
//	client-ssh/        ssh config files for client links
//
// Plugin code lives elsewhere (ADR-002): built-ins in the kit directory that
// KitDir resolves, user plugins in the user home that UserPluginHome
// resolves. A config directory that still carries origins/, components/ or
// clients/ is treated as its own kit directory, so a self-contained checkout
// keeps working. Schema validation reads the kit directory's schema/.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// KitVersion is the newest configuration format this kit understands.
const KitVersion = 1

// Component kinds. The kind selects the algorithm the kit uses to reach the
// desired state on a machine.
const (
	KindInstall   = "install"
	KindAgent     = "agent"
	KindSync      = "sync"
	KindConfigure = "configure"
	// KindPackage declares an artifact an AGENT installs into itself, with
	// the agent owning the clone, the dependency install and the settings
	// record. The kit does not ship the tree and does not reimplement that
	// lifecycle; it asks the agent to install a source and, on teardown,
	// to remove it.
	KindPackage = "package"
)

// Config is the parsed fleet configuration (config.toml).
type Config struct {
	Kit      Kit                `toml:"kit"`
	Deploy   Deploy             `toml:"deploy"`
	Origins  map[string]Origin  `toml:"origins"`
	Machines map[string]Machine `toml:"machines"`
	Secrets  map[string]Secret  `toml:"secrets"`
	Stacks   StackConfig        `toml:"stacks"`
	Profiles map[string]Profile `toml:"profiles"`
}

// Deploy holds fleet-wide create pacing.
//
// Creating a machine is the only apply step an origin provider can see and
// police; component installs are invisible to it. So the pacing limits apply
// to creates, not to applies, and they scope by provider type: providers
// judge a fleet, not a single account.
type Deploy struct {
	// MaxParallelCreates caps how many machines may be created at once for
	// one provider type, across all of its accounts. Zero means the default,
	// 1: creates are serial unless the operator raises this.
	MaxParallelCreates int `toml:"max_parallel_creates"`
	// CreateInterval is the minimum spacing between two creates of one
	// provider type, as a Go duration ("2m", "90s"). Empty or "0s" means no
	// spacing. A fixed, declared interval: not jitter, which would only be
	// an attempt to guess the provider's heuristic.
	CreateInterval string `toml:"create_interval"`
}

// ParallelCreates returns the create slot count for one provider type,
// defaulting to 1 when it is not declared.
func (d Deploy) ParallelCreates() int {
	if d.MaxParallelCreates < 1 {
		return 1
	}
	return d.MaxParallelCreates
}

// Spacing returns the minimum gap between creates of one provider type.
func (d Deploy) Spacing() (time.Duration, error) {
	if strings.TrimSpace(d.CreateInterval) == "" {
		return 0, nil
	}
	v, err := time.ParseDuration(d.CreateInterval)
	if err != nil {
		return 0, fmt.Errorf("[deploy] create_interval %q: %w", d.CreateInterval, err)
	}
	if v < 0 {
		return 0, fmt.Errorf("[deploy] create_interval %q must not be negative", d.CreateInterval)
	}
	return v, nil
}

// StackConfig is the [stacks] table: which presets are switched on. Presence
// of a stack in stacks/ installs nothing on its own.
type StackConfig struct {
	Enabled []string `toml:"enabled"`
}

// Kit holds fleet-wide settings.
type Kit struct {
	Version          int      `toml:"version"`
	DefaultRuntime   string   `toml:"default_runtime"`
	OriginSources    []string `toml:"origin_sources"`
	ComponentSources []string `toml:"component_sources"`
	ClientSources    []string `toml:"client_sources"`
	RedactEnv        []string `toml:"redact_env"`
	// KitSource is the directory the built-in plugins are synced from. It
	// may be empty, in which case the kit source is inferred: a config
	// directory that carries plugin directories is its own source.
	KitSource string `toml:"kit_source"`
}

// Origin is one origin instance: where machines come from, as a plugin type
// plus that plugin's settings.
type Origin struct {
	Type     string         `toml:"type"`
	Region   string         `toml:"region"`
	Template string         `toml:"template"`
	Team     string         `toml:"team"`
	Location string         `toml:"location"`
	Settings map[string]any `toml:"settings"`

	// Lifecycle says whether Stratum owns the machines this origin makes.
	//
	// "owned" (the default): Stratum creates, configures, updates and may
	// delete them. Disposable sandboxes.
	//
	// "adopted": Stratum adopts a machine that already exists and may be
	// in use. Installs must not clobber what it finds, and deleting the
	// machine is refused unless the operator overrides it explicitly.
	// A laptop is adopted by construction.
	//
	// See docs/adr/ADR-008-origin-lifecycle-owned-vs-adopted.md.
	Lifecycle string `toml:"lifecycle"`
}

// LifecycleOwned means Stratum owns the machines this origin makes.
const LifecycleOwned = "owned"

// LifecycleAdopted means the machine already exists and may be in use;
// Stratum adopts it rather than owning its lifecycle.
const LifecycleAdopted = "adopted"

// MachineLifecycle returns the origin's lifecycle, defaulting to "owned"
// when it is not declared. An unset lifecycle must behave exactly as it
// did before the field existed.
func (o Origin) MachineLifecycle() string {
	if o.Lifecycle == "" {
		return LifecycleOwned
	}
	return o.Lifecycle
}

// IsAdopted reports whether the origin's machines are adopted rather than
// owned.
func (o Origin) IsAdopted() bool {
	return o.MachineLifecycle() == LifecycleAdopted
}

// OriginSettings returns the instance's origin settings as a flat key/value
// map: the named fields (region, template, team, location) plus anything in
// [settings]. Named fields win over [settings] when both set the same key.
func (o Origin) OriginSettings() map[string]string {
	out := map[string]string{}
	for k, v := range o.Settings {
		out[k] = fmt.Sprintf("%v", v)
	}
	for k, v := range map[string]string{
		"region": o.Region, "template": o.Template,
		"team": o.Team, "location": o.Location,
	} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// MergeOriginSettings merges an origin instance's settings with a machine's
// [machines.<name>.origin_settings]. The machine wins: an instance is an
// account, a machine is a role, and anything that differs between two
// machines of one account belongs to the machine.
//
// The result is what the adapter receives as STRATUM_ORIGIN_<KEY>.
func MergeOriginSettings(inst Origin, machine map[string]any) map[string]string {
	out := inst.OriginSettings()
	for k, v := range machine {
		out[k] = fmt.Sprintf("%v", v)
	}
	return out
}

// Machine is one deploy target.
type Machine struct {
	// Profile names a reusable set of components, agents and origin
	// defaults this machine inherits. The machine's own fields are the
	// deltas: they win over the profile's.
	Profile        string                    `toml:"profile"`
	Origin         *string                   `toml:"origin"`
	Address        string                    `toml:"address"`
	Runtime        string                    `toml:"runtime"`
	Components     []string                  `toml:"components"`
	Clients        []string                  `toml:"clients"`
	DefaultAgent   string                    `toml:"default_agent"`
	Secrets        []string                  `toml:"secrets"`
	SecretEnv      map[string]string         `toml:"secret_env"`
	Env            map[string]string         `toml:"env"`
	EnvPolicy      *EnvPolicy                `toml:"env_policy"`
	Overrides      map[string]map[string]any `toml:"overrides"`
	OriginSettings map[string]any            `toml:"origin_settings"`
}

// Profile is a reusable set of components, agents and origin defaults that
// machines inherit.
//
// A profile is a plain list, not a hierarchy: it composes lists and does
// not inherit from another profile. A machine names one profile and adds
// its own deltas, so the fleet declares the common shape once and each
// machine says only what is different.
type Profile struct {
	// Origin is the origin instance the machine uses, unless the machine
	// names its own.
	Origin string `toml:"origin"`
	// Components are the components every inheriting machine gets.
	Components []string `toml:"components"`
	// DefaultAgent is the default coding agent, unless the machine names
	// its own.
	DefaultAgent string `toml:"default_agent"`
	// Agents are the agent-kind components every inheriting machine gets.
	Agents []string `toml:"agents"`
}

// EnvPolicy filters the environment passed to a machine. Deny wins over allow.
type EnvPolicy struct {
	Allow []string `toml:"allow"`
	Deny  []string `toml:"deny"`
}

// Secret says where one secret's value comes from. The value itself lives in
// auth.json (or another source), never in config.toml.
type Secret struct {
	Source   string `toml:"source"`
	When     any    `toml:"when"`
	Required *bool  `toml:"required"`
}

// IsRequired reports whether the secret must be present. Absent means required.
func (s Secret) IsRequired() bool {
	if s.Required == nil {
		return true
	}
	return *s.Required
}

type Auth struct {
	Env   []string `toml:"env"`
	Login string   `toml:"login"`
	Keys  []string `toml:"keys"`
}

type Binding struct {
	Env  string `toml:"env"`
	File string `toml:"file"`
}

// Container is the container recipe a podman/docker runtime reads.
type Container struct {
	Image       string            `toml:"image"`
	Command     []string          `toml:"command"`
	Volumes     []string          `toml:"volumes"`
	Ports       []any             `toml:"ports"`
	Environment map[string]string `toml:"environment"`
}

type Doc struct {
	Dir        string
	Config     *Config
	Origins    map[string]*OriginPlugin
	Components map[string]*Component
	Clients    map[string]*ClientPlugin
	// Stacks holds the enabled stack manifests, keyed by name. Empty when
	// [stacks] enabled is empty.
	Stacks map[string]*Stack
	// Provenance records where each machine, component and client came from.
	// Nil when no stack is enabled.
	Provenance *Provenance
	// PluginDirs maps "<axis>/<key>" to the directory a plugin's files live
	// in. Built-ins resolve under Dir; sourced plugins may live elsewhere.
	PluginDirs map[string]string
	// UserHome is the user plugin home (~/.stratum/plugins), scanned for
	// namespaced user plugins. Empty disables the user layer.
	UserHome string
	// KitDir is the directory holding the built-in plugins and schemas. It
	// defaults to KitDir(d.Dir); tests that construct Doc by hand may set it.
	KitDir string
	// recordDirCapable caches which clients' scripts understand
	// STRATUM_CLIENT_RECORD_DIR, keyed by client key. The check reads
	// script files, and the record helpers ask for the segment on
	// every lookup.
	recordDirCapable map[string]bool
}

// MachineOriginPlugin returns the origin plugin a machine comes from, or
// nil when the machine has no origin, the origin is not declared, or the
// plugin is not loaded.
func (d *Doc) MachineOriginPlugin(m Machine) *OriginPlugin {
	if m.Origin == nil {
		return nil
	}
	inst, ok := d.Config.Origins[*m.Origin]
	if !ok {
		return nil
	}
	return d.Origins[inst.Type]
}

// Dir resolves the configuration directory: the dir argument, then
// $STRATUM_CONFIG_DIR, then $XDG_CONFIG_HOME/stratum, then ~/.config/stratum.
func Dir(flag string) string {
	if flag != "" {
		return flag
	}
	if v := os.Getenv("STRATUM_CONFIG_DIR"); v != "" {
		return v
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "stratum")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "stratum")
}

// pluginDir returns the directory a plugin's files live in. A key may be
// namespaced as "user/<key>" to select a user plugin from the user home
// instead of a built-in (ADR-002). Built-ins resolve through PluginDirs,
// which is populated from the kit directory at Load time; the fallback is
// the kit directory for plugins loaded before PluginDirs existed (tests
// that construct Doc by hand).
func (d *Doc) PluginDir(axis, key string) string {
	if IsUserKey(key) {
		bare := strings.TrimPrefix(key, "user/")
		if d.UserHome != "" {
			return filepath.Join(d.UserHome, axis, bare)
		}
	}
	if d.PluginDirs != nil {
		if p, ok := d.PluginDirs[axis+"/"+key]; ok {
			return p
		}
	}
	kit := d.KitDir
	if kit == "" {
		kit = d.Dir
	}
	return filepath.Join(kit, axis, key)
}

// Load reads a configuration directory.
func Load(dir string) (*Doc, error) {
	doc := &Doc{
		Dir:        dir,
		KitDir:     KitDir(dir),
		Origins:    map[string]*OriginPlugin{},
		Components: map[string]*Component{},
		Clients:    map[string]*ClientPlugin{},
		PluginDirs: map[string]string{},
	}

	cfgPath := filepath.Join(dir, "config.toml")
	if _, err := os.Stat(cfgPath); err != nil {
		return nil, fmt.Errorf("config.toml: %w", err)
	}
	cfg, err := decodeFile[Config](cfgPath)
	if err != nil {
		return nil, err
	}
	doc.Config = cfg

	// Built-in plugins come from the kit directory, not the fleet config
	// directory (ADR-002). The kit directory falls back to dir when no kit
	// home is installed, so an unmigrated layout keeps working.
	if err := doc.loadBuiltins(doc.KitDir); err != nil {
		return nil, err
	}

	// User plugin home (~/.stratum/plugins): namespaced user plugins. They
	// are registered under "user/<key>" so they never collide with
	// built-ins; the config opts in by referencing the namespaced key.
	doc.UserHome = UserPluginHome()
	if doc.UserHome != "" {
		if err := doc.loadUserPlugins(); err != nil {
			return nil, err
		}
	}

	if err := doc.loadSources(); err != nil {
		return nil, err
	}
	// Stacks expand before profiles: a stack can create a machine that
	// names a profile, and that machine has to resolve the same way a
	// hand-declared one does.
	//
	// Stacks expand last of the plugin steps: they need the plugin maps
	// so a stack can name any component or client the kit provides, and
	// crossRefs (run by Validate) then sees the machines they created.
	if err := doc.expandStacks(); err != nil {
		return nil, err
	}
	doc.expandProfiles()
	return doc, nil
}

// loadUserPlugins scans the user plugin home for namespaced plugins and
// registers them under "user/<key>" on each axis. A user plugin is a
// whole-bundle copy of a built-in (or a new plugin) under
// ~/.stratum/<axis>/<key>/ with the same manifest file.
func decodeFile[T any](path string) (*T, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var v T
	if err := toml.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &v, nil
}

// pluginDirs lists the subdirectories of dir/kind that contain a manifest.
