# verbs/remote.sh - verb implementations for origins/instabox/origin.sh.
# Sourced by origin.sh; not executable on its own.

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

verb_exec() {
    need_py
    name="${1:?usage: exec <name> -- <cmd...>}"; shift
    [ "${1:-}" = "--" ] && shift
    [ $# -gt 0 ] || fail "exec needs a command after --"
    # Join argv into one shell string for the API's `cmd` field. sh_quote
    # is POSIX-safe: the instance's shell may be dash, which does not
    # understand bash's $'...' quoting.
    cmd=""
    for a in "$@"; do cmd="$cmd $(sh_quote "$a")"; done
    cmd="${cmd# }"
    # Forward the STRATUM_* contract vars via the API's envs object.
    envs_json="$( { env | grep '^STRATUM_' || true; } | python3 -c '
import sys, json
d = {}
for line in sys.stdin:
    line = line.rstrip("\n")
    if "=" not in line: continue
    k, v = line.split("=", 1)
    d[k] = v
print(json.dumps(d))
')"
    timeout="${STRATUM_ORIGIN_EXEC_TIMEOUT:-600}"
    body="$(python3 - "$cmd" "$envs_json" "$timeout" <<'PY'
import json, sys
cmd, envs, timeout = sys.argv[1], json.loads(sys.argv[2]), int(sys.argv[3])
d = {"cmd": cmd, "timeoutSeconds": timeout}
if envs: d["envs"] = envs
print(json.dumps(d))
PY
)"
    api POST "/machines/$name/exec" -H 'Content-Type: application/json' --data "$body"
    [ "$API_CODE" = "200" ] || api_fail "exec on $name"
    rc=0
    python3 - "$API_BODY_FILE" <<'PY' || rc=$?
import json, sys
with open(sys.argv[1]) as f: d = json.load(f)
out = d.get("stdout") or ""
err = d.get("stderr") or ""
if out: sys.stdout.write(out)
if err: sys.stderr.write(err)
if d.get("timedOut"): sys.stderr.write("\n[instabox] exec timed out\n")
code = d.get("exitCode")
sys.exit(code if isinstance(code, int) and 0 <= code <= 255 else 1)
PY
    rm -f "$API_BODY_FILE"
    exit "$rc"
}

verb_push() {
    need_py
    name="$1"; local_path="$2"; remote_path="${3:?usage: push <name> <local> <remote>}"
    [ -f "$local_path" ] || fail "no local file: $local_path"
    mid="$(machine_id "$name")"
    enc="$(python3 -c 'import urllib.parse,sys; print(urllib.parse.quote(sys.argv[1], safe=""))' "$remote_path")"
    api PUT "/machines/$mid/files?path=$enc" \
      -H 'Content-Type: application/octet-stream' --data-binary "@$local_path"
    case "$API_CODE" in
      200|201) rm -f "$API_BODY_FILE"; exit 0 ;;
      *) api_fail "push $local_path to $name" ;;
    esac
}

verb_pull() {
    need_py
    name="$1"; remote_path="$2"; local_path="${3:?usage: pull <name> <remote> <local>}"
    mid="$(machine_id "$name")"
    enc="$(python3 -c 'import urllib.parse,sys; print(urllib.parse.quote(sys.argv[1], safe=""))' "$remote_path")"
    api GET "/machines/$mid/files/content?path=$enc"
    [ "$API_CODE" = "200" ] || api_fail "pull $remote_path from $name"
    mkdir -p "$(dirname "$local_path")"
    cat "$API_BODY_FILE" > "$local_path"
    rm -f "$API_BODY_FILE"
}

verb_url() {
    # Print the public URL of one published port, publishing it first when
    # the sandbox does not carry it yet. Publishing is idempotent
    # server-side (re-publishing keeps the URL), so a client plugin can
    # call this on every link. Access stays `public`: the service behind
    # the port (t3 serve) enforces its own auth.
    need_py
    name="${1:?usage: url <name> <port>}"; port="${2:?usage: url <name> <port>}"
    case "$port" in ''|*[!0-9]*) fail "port must be numeric" ;; esac
    mid="$(machine_id "$name")"
    port_url() { # $1 = API_BODY_FILE, $2 = port -> url on stdout
      python3 - "$1" "$2" <<'PY'
import json, sys
with open(sys.argv[1]) as f: d = json.load(f)
want = int(sys.argv[2])
ports = d.get("ports") if isinstance(d, dict) else d
if ports is None and isinstance(d, dict): ports = [d]
for p in ports or []:
    if isinstance(p, dict) and p.get("port") == want and p.get("url"):
        print(p["url"]); break
PY
    }
    api GET "/machines/$mid/ports"
    [ "$API_CODE" = "200" ] || api_fail "list ports on $name"
    found="$(port_url "$API_BODY_FILE" "$port")"
    rm -f "$API_BODY_FILE"
    if [ -z "$found" ]; then
      api POST "/machines/$mid/ports" -H 'Content-Type: application/json' \
        --data "$(python3 -c 'import json,sys; print(json.dumps({"port": int(sys.argv[1]), "name": "stratum"}))' "$port")"
      case "$API_CODE" in
        200|201)
          found="$(port_url "$API_BODY_FILE" "$port")"
          rm -f "$API_BODY_FILE"
          ;;
        *) api_fail "publish port $port on $name" ;;
      esac
    fi
    [ -n "$found" ] || fail "port $port on $name has no public URL (public ports disabled?)"
    printf '%s\n' "$found"
}
