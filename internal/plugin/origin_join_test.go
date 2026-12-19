package plugin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// The exec verb joins argv into one shell string that the REMOTE shell
// re-parses. The remote shell may be a POSIX sh (dash), which does not
// understand bash's $'...' ANSI-C quoting that printf %q emits for control
// characters. These tests run the real origin scripts with a shim on PATH,
// take the joined command they produce, and run it through sh to prove the
// argv arrives intact - including a multiline argument and an argument
// with a single quote, inside the issue #109 eval program.

// sq returns s as a POSIX single-quoted shell word.
func sq(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// joinProbeArgv is the argv shape the kit sends for a shell-parsed origin,
// built by the same remoteexec.Argv the kit calls: eval plus the program
// that unsets the loader variables and execs bash running a script that
// prints its own arguments, one per line.
func joinProbeArgv() []string {
	hostile := []string{
		"it's", "multi\nline", "a b", "", "dollar$HOME", "star*",
		"~tilde", "semi;colon", "back`tick", `quote"'mix`,
	}
	words := make([]string, 0, len(hostile))
	for _, h := range hostile {
		words = append(words, sq(h))
	}
	script := "printf '%s\\n' " + strings.Join(words, " ")
	return remoteexec.Argv("ssh", script)
}

// joinProbeWant is the output the probe script prints when every argument
// survives the join and the POSIX sh re-parse unchanged.
const joinProbeWant = `it's
multi
line
a b

dollar$HOME
star*
~tilde
semi;colon
back` + "`" + `tick
quote"'mix
`

func originScript(t *testing.T, elem ...string) string {
	t.Helper()
	script, err := filepath.Abs(filepath.Join(append([]string{"../../config/origins"}, elem...)...))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Skipf("origin script not present: %v", err)
	}
	return script
}

// runThroughSh runs a joined command string through sh and returns its
// stdout. sh is dash on the test host, the POSIX shell the quoting must
// survive.
func runThroughSh(t *testing.T, joined string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", joined)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sh -c <joined> failed: %v\njoined=%q\nout=%s", err, joined, out)
	}
	return string(out)
}

func TestSshExecJoinSurvivesPosixSh(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "cmd.txt")
	// The fake ssh records the remote command string it was handed: the
	// last argument of the ssh invocation.
	shim := `#!/usr/bin/env bash
printf '%s' "${@: -1}" > "$SSH_CAPTURE"
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	script := originScript(t, "ssh", "origin.sh")

	argv := append([]string{"exec", "box", "--"}, joinProbeArgv()...)
	cmd := exec.Command("bash", append([]string{script}, argv...)...)
	cmd.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STRATUM_MACHINE_ADDRESS=box",
		"SSH_CAPTURE="+capture,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ssh origin exec failed: %v\n%s", err, out)
	}

	b, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("fake ssh captured nothing: %v", err)
	}
	joined := string(b)
	// The argv must lead with the bare word `eval` followed by the
	// single-quoted program: quoting any part of the program differently
	// stops the remote shell running it.
	if !strings.HasPrefix(joined, "eval '") {
		t.Fatalf("joined command does not lead with the bare eval word: %q", joined)
	}
	if !strings.Contains(joined, "command unset LD_ASSUME_KERNEL") || !strings.Contains(joined, "command exec") {
		t.Fatalf("joined command does not carry the issue #109 eval program: %q", joined)
	}
	if strings.Contains(joined, "$'") {
		t.Fatalf("joined command contains bash ANSI-C quoting a POSIX sh cannot parse: %q", joined)
	}
	if got := runThroughSh(t, joined); got != joinProbeWant {
		t.Fatalf("argv did not survive the join:\ngot  %q\nwant %q", got, joinProbeWant)
	}
}

func TestInstaboxExecJoinSurvivesPosixSh(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "body.json")
	// The fake curl records the --data body and answers the exec endpoint
	// with a successful empty result.
	shim := `#!/usr/bin/env bash
out=""
prev=""
data=""
for a in "$@"; do
  case "$prev" in
    -o) out="$a" ;;
    --data) data="$a" ;;
  esac
  prev="$a"
done
printf '%s' "$data" > "$CURL_CAPTURE"
printf '%s' '{"stdout":"","stderr":"","exitCode":0}' > "$out"
printf '200'
`
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	script := originScript(t, "instabox", "origin.sh")

	argv := append([]string{"exec", "box", "--"}, joinProbeArgv()...)
	cmd := exec.Command("bash", append([]string{script}, argv...)...)
	cmd.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"INSTABOX_API_KEY=test-key",
		"STRATUM_ORIGIN_API_URL=http://127.0.0.1:1",
		"CURL_CAPTURE="+capture,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("instabox origin exec failed: %v\n%s", err, out)
	}

	b, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("fake curl captured nothing: %v", err)
	}
	var body struct {
		Cmd string `json:"cmd"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, b)
	}
	joined := body.Cmd
	if !strings.HasPrefix(joined, "eval '") {
		t.Fatalf("cmd does not lead with the bare eval word: %q", joined)
	}
	if !strings.Contains(joined, "command unset LD_ASSUME_KERNEL") || !strings.Contains(joined, "command exec") {
		t.Fatalf("cmd does not carry the issue #109 eval program: %q", joined)
	}
	if strings.Contains(joined, "$'") {
		t.Fatalf("cmd contains bash ANSI-C quoting a POSIX sh cannot parse: %q", joined)
	}
	if got := runThroughSh(t, joined); got != joinProbeWant {
		t.Fatalf("argv did not survive the join:\ngot  %q\nwant %q", got, joinProbeWant)
	}
}
