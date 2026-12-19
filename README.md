# stratum

Manage a fleet of coding-agent hosts from one configuration.

`stratum` describes what should be on each machine and makes it so. It
replaces a bash kit (`remote-agent-bootstrap`) that did the same thing in
shell; this is the Go rewrite of it.

## The shape

Three plugin axes, named for **where the code runs**:

| Axis | Directory | Question it answers |
|---|---|---|
| Origins | `config/origins/` | How does a machine come to exist, and how do I reach it? |
| Components | `config/components/` | What is on the target host? |
| Clients | `config/clients/` | What on my laptop points at a host? |

A fourth, data-only axis sits beside them: **stacks** (`config/stacks/`).
A stack is a named preset that contributes machines, and the components,
clients and settings they carry. It is switched on by `[stacks] enabled` in
`config.toml` and expands into ordinary machine declarations at load time,
so nothing downstream changes. See
[docs/design/stacks.md](docs/design/stacks.md).

Five component kinds, discriminated by `kind` in `component.toml`:

| Kind | Meaning | Example |
|---|---|---|
| `install` | Put a program on the host | `magpie`, `t3`, `tailscale` |
| `agent` | An install that also declares an agent contract | `pi` |
| `sync` | Make a tree on the host match a source | `dotfiles` |
| `configure` | Mutate another program's settings | `magpie-agent-routing` |
| `package` | Let an agent install an artifact into itself | `pi-packages` |

## Verbs

```
stratum config validate [dir]      check the config directory
stratum config show [dir]          print the resolved fleet
stratum plan [dir] [--host NAME]   print the ordered deploy steps
stratum apply [dir] [--host NAME]  execute the deploy steps
stratum delete [dir] --host NAME   delete a remote machine
stratum graph [dir] [--host NAME]  print the ordered component graph
stratum status [dir] [--host NAME] [--live] fleet status and what to run next
stratum inventory [dir]            declared machines against the provider account
stratum doctor [dir] [--host NAME] check config, tools, secrets and machines
stratum start [dir] --host NAME | --all   power on existing machines
stratum stop [dir] --host NAME | --all    power off machines (asks first)
```

Read-only verbs share `--json` (the report as data) and `-q` (summary only).
`status` adds `--live` to probe each machine over its origin and `--wide`
for the extra columns of the machine table; `plan` accepts neither;
`inventory` adds `--orphans` to list only provider machines `config.toml`
does not declare.

## Where the config lives

`config.toml` says which machines exist and what is on them. Secret
**values** live in `auth.json` (or another source); `config.toml` only
says where each value comes from.

The kit reads `~/.config/stratum/` by default, or the directory you pass.

## Design record

- [docs/design/open-questions.md](docs/design/open-questions.md) - questions
  raised and not yet answered
- [docs/design/cli-surface.md](docs/design/cli-surface.md) - why the CLI looks
  the way it does
- [docs/design/accounts-and-origins.md](docs/design/accounts-and-origins.md) -
  how a machine resolves to its origin
- [docs/design/stacks.md](docs/design/stacks.md) - stacks: provenance and
  expansion built; declarative recipes and `uninstall --stack` not built
- [docs/design/runtime-secrets.md](docs/design/runtime-secrets.md) - fetching
  secrets at run time, proposed not built
- [docs/design/implemented.md](docs/design/implemented.md) - what landed, and why

## Verified

The core paths were run end to end against a real host (an Instabox
sandbox): deploy, verify, uninstall, verify gone, delete, restore. The
purge path, the MCP bridge tick and the Instabox push retry were each
live-tested on the same host.
