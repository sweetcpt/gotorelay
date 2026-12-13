//go:build !unix && !windows

package processrun

import (
	"errors"
	"os"
	"os/exec"
)

func configureCommand(_ *exec.Cmd) {}

func terminateCommandTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}
