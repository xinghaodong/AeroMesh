//go:build !windows

package pccrop

import "os/exec"

func hideSubprocessWindow(_ *exec.Cmd) {}
