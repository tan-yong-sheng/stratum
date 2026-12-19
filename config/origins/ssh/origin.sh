#!/usr/bin/env bash
# origins/ssh/origin.sh - the "you already own this box" provider.
#
# No control plane, no lifecycle. The kit reaches the machine over SSH
# and nothing else. This exists so that EVERY machine in config.toml has
# a provider, and "traditional SSH host" stops being a special case in
# the transport layer.
#
# Contract: identical to origins/instabox/origin.sh.
#
# The target comes from STRATUM_MACHINE_ADDRESS (set by the kit from
# [machines.<name>] address = "user@host[:port]"), falling back to $1
# for standalone use.

set -euo pipefail

fail() { echo "    [FAIL] $*" >&2; exit 1; }

# sh_quote prints one argv word so a POSIX sh on the far side re-parses it
# as the same word. printf %q is not portable: for control characters it
# emits bash's $'...' ANSI-C quoting, which dash and other POSIX shells
# pass through literally, so the remote shell would hand bash a different
# word. Words made only of safe characters stay bare - the kit's
# env-clearing assignments rely on keeping their NAME= form - and anything
# else is single-quoted with the '\'' escape.
sh_quote() {
  case "$1" in
    ''|*[!A-Za-z0-9_./:@%+=,-]*)
      printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"
      ;;
    *) printf '%s' "$1" ;;
  esac
}

verb="${1:-}"; shift || true
target="${STRATUM_MACHINE_ADDRESS:-${1:-}}"
[ -n "$target" ] || fail "no target: set [machines.<name>] address or pass one"

# Split user@host[:port] the way ssh does. Port may also come from
# STRATUM_ORIGIN_PORT / the provider settings.
ssh_port="${STRATUM_ORIGIN_PORT:-22}"
ssh_host="$target"
ssh_user=""
case "$target" in
  *@*) ssh_user="${target%%@*}"; ssh_host="${target#*@}" ;;
esac
case "$ssh_host" in
  *:*)
    # Only treat a trailing :NNN as a port when it is all digits.
    tail="${ssh_host##*:}"
    case "$tail" in
      ''|*[!0-9]*) : ;;
      *) ssh_port="$tail"; ssh_host="${ssh_host%:*}" ;;
    esac
    ;;
esac

ssh_args=(-p "$ssh_port" -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new)
[ -n "$ssh_user" ] && ssh_host="$ssh_user@$ssh_host"
[ -n "${STRATUM_ORIGIN_IDENTITY_FILE:-}" ] && ssh_args+=(-i "$STRATUM_ORIGIN_IDENTITY_FILE")

case "$verb" in

  exists)
    # BatchMode: never prompt. A host that needs a password is "unknown"
    # to an automated kit, not "absent" - exit 2 so the kit does not
    # silently skip it.
    if ssh "${ssh_args[@]}" "$ssh_host" true 2>/dev/null; then exit 0; fi
    # Distinguish "unreachable" from "reachable but command failed".
    if ssh "${ssh_args[@]}" "$ssh_host" true 2>&1 | grep -qi "connection refused\|no route\|timed out\|name or service"; then
      exit 1
    fi
    exit 2
    ;;

  exec)
    # The kit calls: exec <name> -- <argv...>. Strip the name and the
    # "--", then join argv into one quoted shell string so the remote
    # shell re-parses it into the same argv. Quoting matters: an
    # unquoted join would split a `bash -c <script>` argument at its
    # spaces, and the script would not run. sh_quote is POSIX-safe: the
    # remote shell may be dash, which does not understand bash's $'...'
    # quoting.
    name="${1:?usage: exec <name> -- <cmd...>}"; shift
    [ "${1:-}" = "--" ] && shift
    [ $# -gt 0 ] || fail "exec needs a command after --"
    cmd=""
    for a in "$@"; do cmd="$cmd $(sh_quote "$a")"; done
    cmd="${cmd# }"
    ssh "${ssh_args[@]}" "$ssh_host" "$cmd"
    ;;

  push)
    src="${1:?usage: push <local> <remote>}"; dst="${2:?}"
    scp "${ssh_args[@]}" -r "$src" "$ssh_host:$dst"
    ;;

  pull)
    src="${1:?usage: pull <remote> <local>}"; dst="${2:?}"
    scp "${ssh_args[@]}" -r "$ssh_host:$src" "$dst"
    ;;

  ssh-config)
    name="${1:-machine}"
    cat <<EOF
Host $name
  HostName ${ssh_host%%@*}
  User ${ssh_user:-$USER}
  Port $ssh_port
  $( [ -n "${STRATUM_ORIGIN_IDENTITY_FILE:-}" ] && echo "IdentityFile $STRATUM_ORIGIN_IDENTITY_FILE" )
  StrictHostKeyChecking accept-new
EOF
    ;;

  *)
    fail "verb '$verb' is not supported by the ssh provider (no control plane)"
    ;;
esac
