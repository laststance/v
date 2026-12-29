//go:build darwin

package main

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// systemClipboardCopy writes to the macOS pasteboard because Terminal.app ignores OSC 52.
func systemClipboardCopy(text string) {
	// v waits for pbcopy, so a stuck pasteboard must not stop v for good.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/pbcopy")
	cmd.Stdin = strings.NewReader(text)
	_ = cmd.Run()
}
