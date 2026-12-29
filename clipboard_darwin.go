//go:build darwin

package main

import (
	"context"
	"os"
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
	// pbcopy reads its input in the locale's encoding, and v always sends UTF-8.
	cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8")
	cmd.Stdin = strings.NewReader(text)
	_ = cmd.Run()
}
