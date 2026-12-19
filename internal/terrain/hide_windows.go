//go:build windows

package terrain

import (
	"os/exec"
	"syscall"
)

func hideSubprocess(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}
