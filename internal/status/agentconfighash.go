package status

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tan-yong-sheng/stratum/internal/config"
	"github.com/tan-yong-sheng/stratum/internal/remoteexec"
)

// agentConfigHashError is the sentinel the remote script prints when a path
// exists but its hash could not be computed. The parser keeps it and
// agentConfigHashes turns it into a problem: a path that cannot be hashed
// is not a path that is missing.
const agentConfigHashError = "ERROR"

// agentConfigHashTimeout bounds one hash probe. The origin adapter runs on
// the operator's machine and talks to a remote host, so a wedged adapter
// or an unreachable host must not stall the whole fleet report.
var agentConfigHashTimeout = 30 * time.Second

// agentConfigHashWaitDelay bounds the wait for a killed probe to be
// reaped. A child that inherited the probe's output pipe would keep it
// open, and the reap would then wait for that child to exit - after the
// deadline, and for as long as the child lives.
var agentConfigHashWaitDelay = 5 * time.Second

// agentConfigHashOutputLimit bounds the probe's standard output. A hash
// probe prints one line per declared path, so a few KiB is ample; a
// remote or adapter that streams without end must not be able to
// exhaust the control plane's memory during `status --live`.
const agentConfigHashOutputLimit = 1 << 20

// boundedBuffer keeps at most limit bytes and records that it dropped
// the rest, so the caller can turn truncation into a probe error
// instead of parsing a silently shortened answer.
type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() >= b.limit {
		b.truncated = true
		return len(p), nil
	}
	room := b.limit - b.buf.Len()
	if len(p) > room {
		b.buf.Write(p[:room])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

// agentConfigHashPattern is the only hash shape the remote script produces.
// Anything else on the stream is not a hash and is dropped rather than
// reported as one.
var agentConfigHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// parseAgentConfigOutput reads the script's lines into path -> hash. A
// missing path is kept with an empty hash, so the comparison can report it;
// a failed hash is kept as agentConfigHashError; a line whose hash is
// neither MISSING, ERROR nor a sha256 digest is ignored.
func parseAgentConfigOutput(out string) map[string]string {
	result := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		path, hash, ok := strings.Cut(line, "\t")
		if !ok || path == "" {
			continue
		}
		hash = strings.TrimSpace(hash)
		switch {
		case hash == "MISSING":
			result[path] = ""
		case hash == agentConfigHashError:
			result[path] = agentConfigHashError
		case agentConfigHashPattern.MatchString(hash):
			result[path] = hash
		}
	}
	return result
}

// agentConfigHashFailures names the paths whose hash the remote script
// reported as ERROR.
func agentConfigHashFailures(hashes map[string]string) []string {
	var failed []string
	for path, hash := range hashes {
		if hash == agentConfigHashError {
			failed = append(failed, path)
		}
	}
	sort.Strings(failed)
	return failed
}

// agentConfigComparableHashes drops the failed paths from a hash map and
// names them. The ERROR sentinel is how a failure is DETECTED, but it is
// not a content hash: if it stayed in the map it would be counted as a
// digest by agentConfigReference and could become the fleet reference, so
// a probe failure would be reported as a match (or as drift against the
// sentinel) instead of a problem.
//
// A failed path is left OUT of the map rather than mapped to "": "" means
// "missing on this machine", and the path was present - it just could
// not be hashed. The caller keeps the named paths so it can leave them
// out of the comparison for that machine.
func agentConfigComparableHashes(hashes map[string]string) (map[string]string, map[string]bool) {
	out := make(map[string]string, len(hashes))
	unhashed := make(map[string]bool)
	for path, hash := range hashes {
		if hash == agentConfigHashError {
			unhashed[path] = true
			continue
		}
		out[path] = hash
	}
	return out, unhashed
}

// agentConfigMachine is one machine's hashes for one agent, the input to
// the comparison. A path absent from Hashes, or mapped to "", was missing
// on that machine.

// agentConfigHashes probes one machine for one agent's portable paths.
//
// A path that exists but cannot be hashed is reported as a problem, not as
// absence, and it does NOT discard the hashes of the other paths: one
// unhashable file would otherwise hide the drift on every portable path
// of that agent, and the fleet would read as clean because the machine was
// skipped wholesale. The failed path is kept in the map under the
// ERROR sentinel, so the caller can name it, and the paths that did hash
// are still compared.
//
// The error is returned alongside the map so the caller records the
// problem, and the map is returned too so the caller keeps the paths that
// did hash. The same holds for a probe that exited non-zero: the exit
// status is reported as a problem, and the hashes the probe printed before
// it failed are kept and compared.
//
// A path the probe never answered for is reported as a hashing problem
// too, not as a missing path: the probe said nothing about it, so nothing
// is known about the file.
func agentConfigHashes(d *config.Doc, machineName string, m config.Machine, agent *config.AgentContract) (map[string]string, error) {
	script := agentConfigHashScript(agent)
	if script == "" {
		return map[string]string{}, nil
	}
	originScript, env, originType, err := originFor(d, m)
	if err != nil {
		return nil, err
	}
	if originScript == "" {
		return nil, fmt.Errorf("no origin")
	}

	// The probe runs under a non-login, non-rc bash in privileged
	// mode, the same shape internal/apply uses for its own remote
	// commands: no profile, no rc file, no BASH_ENV and no imported
	// function can reach it. `-lc` would source the remote user's
	// profile, which is exactly the attacker-influenced PATH the trust
	// rule exists to ignore. remoteexec.Argv adds the issue #109
	// env-clearing prefix for a shell-parsed origin, so the probe shell
	// is born unmapped.
	args := append([]string{"exec", machineName, "--"}, remoteexec.Argv(originType, script)...)
	out, code, problem := runHashOriginCapture(originScript, args, env)

	// Whatever the probe managed to print is parsed, even when the probe
	// failed. A failure reports that the probe is not trustworthy; it
	// does not make the hashes it already printed worthless. Dropping
	// the whole output would hide the drift on every path that DID hash
	// behind one failure at the end of the run.
	hashes := parseAgentConfigOutput(out)

	// A path the probe never answered for is NOT missing: "missing" means
	// the target does not have the file, and the probe says nothing about
	// that. It means the probe did not answer, which is a hashing problem
	// like the ERROR sentinel: nothing is known about the file, and
	// nothing was compared. Such a path is kept under the ERROR sentinel
	// so the caller leaves it out of the comparison and records a
	// problem, instead of reporting a false "missing" verdict.
	declared := agentConfigPortablePaths(agent)
	var unanswered []string
	for _, p := range declared {
		if _, ok := hashes[p]; !ok {
			unanswered = append(unanswered, p)
		}
	}

	// The problems are collected rather than returned one at a time, so
	// the caller records one problem per machine that names every reason
	// the probe failed.
	var problems []string
	if problem != nil {
		problems = append(problems, problem.Error())
	}
	// A negative code means the probe never produced an exit status at
	// all (it timed out or could not be run); the problem above already
	// says so.
	if code > 0 {
		problems = append(problems, fmt.Sprintf("exit %d", code))
	}
	// The failed paths are named BEFORE the unanswered ones join the
	// map, so a path the probe never answered for is reported once, as
	// unanswered, and not twice.
	if failed := agentConfigHashFailures(hashes); len(failed) > 0 {
		// The failed path stays in the map under the ERROR sentinel, and
		// the paths that did hash are returned with it. The caller records
		// the problem and still compares the rest.
		problems = append(problems, "hash failed for "+strings.Join(failed, ", "))
	}
	if len(unanswered) > 0 {
		problems = append(problems, "no result for "+strings.Join(unanswered, ", "))
		// The unanswered path joins the map under the ERROR sentinel, so
		// the caller leaves it out of the comparison: nothing was
		// compared for it, and a path that was never hashed is not a
		// path that is missing.
		for _, p := range unanswered {
			hashes[p] = agentConfigHashError
		}
	}
	if len(problems) > 0 {
		return hashes, errors.New(strings.Join(problems, "; "))
	}
	return hashes, nil
}

// probeEnv returns the environment for the origin adapter: the
// operator's environment minus the loader and interpreter variables a
// caller could use to run code inside the probe's helpers. HOME and
// PATH are kept - the script expands $HOME and the adapter needs its
// own PATH to find ssh or the local shell - and the STRATUM_* and
// SSH_* variables the adapter authenticates with are untouched. This is
// the same boundary internal/apply's trusted digest uses, applied one
// layer earlier so it also covers the adapter process itself.
func probeEnv(extraEnv map[string]string) []string {
	drop := map[string]bool{
		"BASH_ENV": true, "ENV": true, "CDPATH": true,
		"PERL5LIB": true, "PERL5OPT": true, "PYTHONPATH": true, "PYTHONSTARTUP": true,
		"RUBYOPT": true, "RUBYLIB": true, "NODE_OPTIONS": true,
	}
	env := make([]string, 0, len(os.Environ())+len(extraEnv))
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if drop[key] || strings.HasPrefix(key, "LD_") || strings.HasPrefix(key, "DYLD_") {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	return env
}

// runHashOriginCapture runs an origin adapter and captures its standard output,
// which for a hash probe carries only hashes. Standard error is dropped for
// the same reason runOrigin swallows both: an adapter may echo an
// authenticated request, and that must not reach a terminal or a CI log.
//
// It returns the output, the exit code, and the problem that stopped the
// probe, if any. The output is returned even when there is a problem: the
// caller decides what a partial answer is worth, and a probe that hashed
// some paths before it failed still knows those paths' content.
func runHashOriginCapture(script string, args []string, extraEnv map[string]string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), agentConfigHashTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "bash", append([]string{script}, args...)...)
	cmd.Env = probeEnv(extraEnv)
	// Killing the adapter is not enough: a child that inherited the
	// stdout pipe would hold it open, and a read that waits for the pipe
	// to close would outlive the deadline. WaitDelay bounds that wait
	// after the context fires, so the reap cannot hang either.
	cmd.WaitDelay = agentConfigHashWaitDelay

	// The read runs in a goroutine and the deadline is raced against it,
	// the same shape runOrigin uses in live.go: the answer is the first
	// of the two, so a probe that never finishes is a timeout, not a
	// stall. The output is bounded, so a probe that streams without end
	// is truncated and reported rather than buffered without limit.
	stdout := &boundedBuffer{limit: agentConfigHashOutputLimit}
	cmd.Stdout = stdout
	type capture struct {
		out       string
		truncated bool
		err       error
	}
	done := make(chan capture, 1)
	go func() {
		err := cmd.Run()
		done <- capture{stdout.buf.String(), stdout.truncated, err}
	}()

	timeout := fmt.Errorf("timed out after %s", agentConfigHashTimeout)
	select {
	case res := <-done:
		if res.truncated {
			return res.out, -1, fmt.Errorf("probe output exceeded %d bytes", agentConfigHashOutputLimit)
		}
		if res.err == nil {
			return res.out, 0, nil
		}
		if ctx.Err() != nil {
			return res.out, -1, timeout
		}
		// The probe's process ended but its output pipe stayed open,
		// because a child of the probe inherited it. The reap gave up
		// after WaitDelay, so the probe never finished as far as this
		// call is concerned: that is a timeout, not a result.
		if errors.Is(res.err, exec.ErrWaitDelay) {
			return res.out, -1, timeout
		}
		if ee, ok := res.err.(*exec.ExitError); ok {
			return res.out, ee.ExitCode(), nil
		}
		return res.out, -1, res.err
	case <-ctx.Done():
		// The deadline fired. The probe's own output is worth keeping
		// if it can be had without waiting past the deadline: the read
		// is bounded by WaitDelay, so the reap of a killed probe (and
		// of a child holding its output pipe) cannot hold this open
		// for longer than that.
		select {
		case res := <-done:
			return res.out, -1, timeout
		case <-time.After(agentConfigHashWaitDelay):
			return "", -1, timeout
		}
	}
}
