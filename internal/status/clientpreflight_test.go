package status

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tan-yong-sheng/stratum/internal/config"
)

// remoteProbeDoc is a doc with one client that declares remote
// preflight checks, linked to the machine under test.
func remoteProbeDoc() *config.Doc {
	return &config.Doc{
		Clients: map[string]*config.ClientPlugin{
			"t3": {
				Name: "t3",
				Preflight: []config.ClientPreflight{
					{ID: "cli", Kind: "binary", Bin: "t3", Side: "remote"},
					{ID: "svc", Kind: "probe", Command: "systemctl --user is-active t3.service",
						Failure: "wrong_mode", Side: "remote"},
				},
			},
		},
	}
}

// remoteProbeOrigin writes a fake origin that runs the command it is
// handed, with the stub dir first on PATH. The stub dir holds the
// commands the checks look for.
func remoteProbeOrigin(t *testing.T, stubs map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	stubDir := filepath.Join(dir, "stubs")
	if err := os.MkdirAll(stubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(stubDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(dir, "origin.sh")
	// The command is the last argv element: the kit wraps it in the
	// issue #109 env-clearing prefix and the login bash flags, so the
	// position of the command text depends on the origin type.
	write(t, script, "#!/bin/bash\nexport PATH=\""+stubDir+":/usr/bin:/bin\"\nbash -c \"${@: -1}\"\n")
	return script
}

// The remote preflight checks run on the target through the origin's
// exec verb, one probe per check, with the command the operator
// declared - not the wrapper the kit runs it through.
func TestClientRemoteProbesReportsEachCheck(t *testing.T) {
	script := remoteProbeOrigin(t, map[string]string{
		"t3":        "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 0.1.13; fi\nexit 0\n",
		"systemctl": "#!/bin/sh\nexit 3\n",
	})
	m := config.Machine{Clients: []string{"t3"}}
	probes := clientRemoteProbes(remoteProbeDoc(), script, "fake", "box", nil, m)
	if len(probes) != 2 {
		t.Fatalf("probes = %+v, want one per remote check", probes)
	}
	if probes[0].Component != "t3 preflight cli" || !probes[0].OK {
		t.Errorf("binary probe = %+v, want a passing t3 preflight cli", probes[0])
	}
	if probes[0].Command != "t3" || !strings.HasSuffix(probes[0].Detail, "/t3") {
		t.Errorf("binary probe command/detail = %q/%q, want the declared bin and the resolved path",
			probes[0].Command, probes[0].Detail)
	}
	if probes[1].Component != "t3 preflight svc" || probes[1].OK {
		t.Errorf("probe = %+v, want a failing t3 preflight svc", probes[1])
	}
	if probes[1].Command != "systemctl --user is-active t3.service" {
		t.Errorf("probe command = %q, want the declared command", probes[1].Command)
	}
	if !strings.Contains(probes[1].Detail, "exited 3") {
		t.Errorf("probe detail = %q, want it to name the exit code", probes[1].Detail)
	}
	if probes[1].Advisory {
		t.Error("a blocking probe failure must not be advisory")
	}
}

// A transport failure is not a check result: the report says the checks
// did not run instead of showing a missing binary or a passed probe.
func TestClientRemoteProbesReportsATransportFailure(t *testing.T) {
	m := config.Machine{Clients: []string{"t3"}}
	probes := clientRemoteProbes(remoteProbeDoc(), filepath.Join(t.TempDir(), "missing.sh"), "fake", "box", nil, m)
	if len(probes) != 1 {
		t.Fatalf("probes = %+v, want one transport probe", probes)
	}
	if probes[0].OK {
		t.Errorf("transport probe OK = true, want false: %+v", probes[0])
	}
	if !strings.Contains(probes[0].Detail, "unreachable") {
		t.Errorf("transport probe detail = %q, want it to say the checks did not run", probes[0].Detail)
	}
}

// A failed check on a target that stops answering is unreachable, not a
// failed check: the report re-probes `true` before believing the failure.
func TestClientRemoteProbesTreatsAFailureAfterALostTargetAsUnreachable(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "origin.sh")
	// The target answers the batch but not the follow-up reachability
	// probe: the connection dropped between the two.
	write(t, script, "#!/bin/bash\nexport PATH=/usr/bin:/bin\ncmd=\"${@: -1}\"\n"+
		"case \"$cmd\" in\n"+
		"  *\"; true'\") exit 1 ;;\n"+
		"esac\n"+
		"bash -c \"$cmd\"\n")
	m := config.Machine{Clients: []string{"t3"}}
	probes := clientRemoteProbes(remoteProbeDoc(), script, "fake", "box", nil, m)
	if len(probes) != 1 || probes[0].OK {
		t.Fatalf("probes = %+v, want a single failing transport probe", probes)
	}
	if !strings.Contains(probes[0].Detail, "unreachable") {
		t.Errorf("detail = %q, want it to say the checks did not run", probes[0].Detail)
	}
}
