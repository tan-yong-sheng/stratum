package apply

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// fakeOriginScript is the fake origin the apply tests share. The kit calls
// it as `exec <machine> -- <argv>`, where <argv> for a shell-parsed origin
// is the issue #109 shape: eval plus the program that unsets the loader
// variables and execs bash. The fixture records the exact argv of every
// exec in $ARGV_LOG and refuses an argv that is not that shape, so a
// regression that drops the env-clearing program fails every test that
// uses it instead of running unguarded.
const fakeOriginScript = `#!/usr/bin/env bash
case "$1" in
  exists) exit 0 ;;
  exec)
    shift 2
    [ "$1" = "--" ] && shift
    printf '\037' >> "$ARGV_LOG"
    for a in "$@"; do printf '%s\036' "$a" >> "$ARGV_LOG"; done
    if [ "$1" != "eval" ] || [ "$#" -ne 2 ]; then
      echo "fake origin: argv is not the issue #109 eval shape: $*" >&2
      exit 97
    fi
    eval "$2"
    exit $?
    ;;
  push)
    # The kit calls: push <machine> <local> <remote>.
    cp "$3" "$4" 2>/dev/null || true
    ;;
esac
exit 0
`

// writeFakeOrigin installs the shared fake origin script and auth.json
// under dir and points ARGV_LOG at dir/argv.log. It returns the argv log
// path.
func writeFakeOrigin(t *testing.T, dir string) string {
	t.Helper()
	pluginDir := filepath.Join(dir, "origins", "fake")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "origin.sh"), []byte(fakeOriginScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"origins":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "argv.log")
	t.Setenv("ARGV_LOG", log)
	return log
}

// readArgvLog parses the argv log into one argv per exec call.
func readArgvLog(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var calls [][]string
	for _, rec := range strings.Split(string(data), "\037") {
		fields := strings.Split(rec, "\036")
		// Every record ends with the separator after its last arg.
		if n := len(fields); n > 0 && fields[n-1] == "" {
			fields = fields[:n-1]
		}
		if len(fields) == 0 || (len(fields) == 1 && fields[0] == "") {
			continue
		}
		calls = append(calls, fields)
	}
	return calls
}

// TestFakeOriginSeesTheIssue109Program proves the shared fixture receives
// and runs the exact argv the kit sends a shell-parsed origin: eval plus
// the program that unsets the loader variables and execs bash.
func TestFakeOriginSeesTheIssue109Program(t *testing.T) {
	dir := t.TempDir()
	log := writeFakeOrigin(t, dir)

	const cmd = "printf 'probe-ok\\n'"
	argv := append([]string{"exec", "box", "--"}, remoteexec.Argv("fake", cmd)...)
	script := filepath.Join(dir, "origins", "fake", "origin.sh")
	c := exec.Command("bash", append([]string{script}, argv...)...)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("fake origin exec failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "probe-ok") {
		t.Fatalf("fake origin output = %q, want the command to have run", out)
	}

	got := readArgvLog(t, log)
	want := [][]string{remoteexec.Argv("fake", cmd)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded argv = %q, want %q", got, want)
	}
	prog := got[0][1]
	if !strings.HasPrefix(prog, "command unset LD_ASSUME_KERNEL") || !strings.Contains(prog, " LD_PRELOAD ") {
		t.Fatalf("program does not unset the loader variables: %q", prog)
	}
	if !strings.Contains(prog, "command exec 'bash' '--noprofile' '--norc' '-p' '-c'") {
		t.Fatalf("program does not exec the hardened bash: %q", prog)
	}
}
