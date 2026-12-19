package apply

// Copying a client plugin to a remote machine.
//
// pushClient sends the client's plugin directory to the target and
// captureOutput runs a command there and reports what it printed and
// what it exited with.

import (
	"fmt"
	"os"
	"path/filepath"
)

func pushClient(mc *ctx, localDir, remoteDir string) error {
	entries, err := os.ReadDir(localDir)
	if err != nil {
		return err
	}
	if err := mc.mkdir([]string{remoteDir}); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := mc.push(filepath.Join(localDir, e.Name()), remoteDir+"/"+e.Name()); err != nil {
			return fmt.Errorf("push client %s: %w", e.Name(), err)
		}
	}
	return nil
}

// clientConfig merges the manifest [config], clients/<name>/config.toml
// [config], and the machine's overrides for this client.

// captureOutput runs a remote command and returns stdout/stderr combined,
// the exit code, and any transport error.
func (c *ctx) captureOutput(cmd string) (string, int, error) {
	out, code, err := runCapture(c.script, append([]string{"exec", c.name, "--"}, c.remoteBashArgv(cmd)...), c.env)
	return out, code, err
}
