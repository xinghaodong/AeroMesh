//go:build !windows

package meshcrop

import "os/exec"

func hideSubprocessWindow(_ *exec.Cmd) {}
