//go:build !windows

package terrain

import "os/exec"

func hideSubprocess(_ *exec.Cmd) {}
