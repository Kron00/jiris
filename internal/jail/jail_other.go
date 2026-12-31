//go:build !linux || !amd64

package jail

import "os/exec"

// Start is only cmd.Start here. The recorder runs on Linux. A Mac runs the check of build.sh.
func Start(cmd *exec.Cmd, _ Files) error { return cmd.Start() }
