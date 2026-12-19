# AGENTS.md - stratum

Instructions for coding agents working in this repository.

## What this is

`stratum` is a Go CLI that manages a fleet of coding-agent hosts from one
declarative configuration. It replaces the bash kit `remote-agent-bootstrap`.
One binary, verbs that mutate. See `README.md` for the user-facing shape
and `docs/adr/` for the decisions behind it.

## Commands

| Command | Purpose |
|---|---|
| `go build ./...` | Build all packages |
| `go test ./...` | Run the test suite; this is the only automated gate |
| `go vet ./...` | Static checks |
| `gofmt -l .` | Must print nothing |

There is no Makefile, no CI config, and no lint config in the repo.
Go 1.24.0 (`go.mod`); deps are `pelletier/go-toml/v2`,
`santhosh-tekuri/jsonschema/v6`, `golang.org/x/text`.

The config directory is the `[dir]` argument or `$STRATUM_CONFIG_DIR`; there
is no `--config` flag. A scratch dir needs a `config.toml`, and
`$STRATUM_KIT_DIR` points at the plugin axes so they resolve without an
installed kit:

```
cp config/config.toml /tmp/stratum-dev/config.toml
STRATUM_CONFIG_DIR=/tmp/stratum-dev STRATUM_KIT_DIR=$PWD/config \
  go run ./cmd/stratum config validate
```

## Layout

```
cmd/stratum/          CLI entry: main.go plus one file per verb group
internal/config/      config.toml loader, plugin manifests, validation
internal/plan/        ordered deploy steps from the resolved config
internal/apply/       mutating executor: apply, update, delete, lifecycle;
                      the plugin scripts (origin.sh, install.sh) run here
internal/status/      status, inventory, doctor, drift, live probes
internal/kit/         built-in plugin code: kit source, kit dir, sync, status
internal/plugin/      user-owned plugin copies: eject, diff, reset
internal/lockfile/    per-machine record of what was applied
config/config.toml    this repo's own fleet intent (live config, see Gotchas)
config/origins/       origin plugins: how a machine comes to exist
config/components/    component plugins: what is on the host
config/clients/       client plugins: what on your laptop points at a host
config/stacks/        data-only presets that expand into machines
config/schema/        JSON Schemas for every manifest
docs/adr/             design decisions (ADR-001 through ADR-012)
docs/design/          proposals, open questions, implemented records
references/           legacy bash kit; gitignored, NOT current behavior
```

## Config model

Three plugin axes, named for where the code runs, plus one data axis:

- `origins/`: machine lifecycle (create, start, stop, delete, exec, ssh-config)
- `components/`: state on the host
- `clients/`: local links from the laptop to a host
- `stacks/`: named presets switched on by `[stacks] enabled` in `config.toml`

A component's `kind` in `component.toml` selects the algorithm. Five kinds:
`install`, `agent`, `sync`, `configure`, `package`. The constants live in
`internal/config/config.go`; `package` is the kind where an agent installs
an artifact into itself (see `docs/design/implemented/components.md`).

Secrets are split from intent: `config.toml` names sources, `auth.json`
holds values. `config/README.md` documents the install layout
(`~/.stratum/kit/` for plugin code, `~/.config/stratum/` for fleet config
and state).

## Invariants

- Never commit secrets. `auth.json` and `*.local.json` are gitignored.
  `config/auth.example.json` is the template and is deliberately NOT named
  `auth.json`: a whole-directory copy must never overwrite live secret
  values (that was a real incident).
- Secret values never appear in argv, plan output, status output, or logs.
- `apply` and `update` support `--dry-run`: it prints the plan and changes
  nothing. `--force` re-runs unchanged components; `--allow-unlisted`
  asserts a machine is disposable. `delete`, `start`, `stop` and
  `snapshot save` have no dry-run; `delete` asks before it destroys.
- Lockfiles (`locks/<machine>.toml` in the config dir) are per-machine
  state, not source, and are gitignored.
- `references/` is the old bash kit. It is gitignored and nothing in `cmd/`
  or `internal/` reads it. Do not treat it as current behavior; the ADRs
  in `docs/adr/` govern the Go code.
- `docs/design/implemented.md` and `docs/design/implemented/` record what
  landed and why; `docs/design/open-questions.md` records known gaps.
  Check both before calling something missing.

## Where to look

| Task | Start here |
|---|---|
| Add or change a CLI verb | `cmd/stratum/` + `internal/apply/` or `internal/status/` |
| Config parsing or validation | `internal/config/` + `config/schema/` |
| Deploy ordering | `internal/plan/plan.go` |
| Apply / update / delete behavior | `internal/apply/` |
| Fleet status, inventory, doctor | `internal/status/` |
| Plugin loading and kit homes | `internal/kit/`, `internal/config/kit.go` |
| User-owned plugin copies (eject/diff/reset) | `internal/plugin/` |
| Per-machine applied state | `internal/lockfile/` |
| Plugin manifest format | `config/schema/*.schema.json` |

## Gotchas

- `config/config.toml` is the maintainer's live fleet intent, not a
  fixture. Do not edit it to experiment; use a temp config dir or tests.
- `stratum update` skips `configure` and `sync` components: re-running
  `install.sh` IS their update. Components without an `update.sh` are
  skipped too.
- There is no CI. A change is verified by `go build ./...`, `go vet
  ./...`, `gofmt -l .`, and `go test ./...` run locally, plus a manual
  `stratum plan` / `--dry-run` against a scratch config dir for behavior
  changes.
