//go:build !unix

package provider

import "os/exec"

// CommandContext supplies process cancellation on other workstation platforms.
func cancelProcessGroup(*exec.Cmd) {}
