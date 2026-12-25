//go:build windows

package main

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

func hideSplatSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &windows.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}
