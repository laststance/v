//go:build !darwin

package main

// systemClipboardCopy is a no-op outside macOS; supporting terminals receive OSC 52.
func systemClipboardCopy(string) {}
