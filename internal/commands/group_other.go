//go:build !unix

package commands

import "os/exec"

// Only the program itself is stopped here, and not what it has started.
func apart(*exec.Cmd) {}

func killGroup(*exec.Cmd) {}
