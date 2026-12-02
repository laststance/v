//go:build darwin

package main

import (
	"os/exec"
	"strings"
)

// systemClipboardCopy writes to the macOS pasteboard because Terminal.app ignores OSC 52.
func systemClipboardCopy(text string) {
	cmd := exec.Command("/usr/bin/pbcopy")
	cmd.Stdin = strings.NewReader(text)
	_ = cmd.Run()
}
