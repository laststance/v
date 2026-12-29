//go:build !darwin

package main

import (
	"fmt"
	"os"
)

// processDirectory returns the current directory of a process, or "" when the system does not tell.
// pane.workingDirectory calls it.
func processDirectory(pid int) string {
	path, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	return path
}
