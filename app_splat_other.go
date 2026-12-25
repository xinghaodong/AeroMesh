//go:build !windows

package main

import "os/exec"

func hideSplatSubprocess(_ *exec.Cmd) {}
