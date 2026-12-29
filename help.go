package main

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// helpRow is one line of a helpSection: the keys or flags on the left, what they do on the right.
type helpRow struct {
	names       []string
	description string
}

// helpSection is one titled list on the --help screen.
type helpSection struct {
	title string
	note  string // plain text after the title; empty for most sections
	rows  []helpRow
}

// helpSections is the body of the --help screen.
//
// Keep every line within 59 columns, so it does not wrap in one half of a 120-column split.
var helpSections = []helpSection{
	{title: "Usage:", rows: []helpRow{
		{[]string{"v"}, "Open two shells in the current directory"},
	}},
	{title: "Controls:", note: "press Ctrl+G, release it, then press one key", rows: []helpRow{
		{[]string{"Left", "Ctrl+B"}, "Focus the pane on the left"},
		{[]string{"Right", "Ctrl+F"}, "Focus the pane on the right"},
		{[]string{"Up", "Down"}, "Page through what scrolled off"},
		{[]string{"s"}, "Split the focused pane to its right"},
		{[]string{"-", "+"}, "Narrow or widen the focused pane"},
		{[]string{"x"}, "Close the focused pane and its running job"},
		{[]string{"Ctrl+G"}, "Send a literal Ctrl+G to the shell"},
		{[]string{"Esc"}, "Cancel without doing anything"},
	}},
	{title: "Mouse:", note: "while split", rows: []helpRow{
		{[]string{"Click"}, "Focus a pane"},
		{[]string{"Drag"}, "Select text and copy it; Command+V pastes"},
		{[]string{"Wheel"}, "Scroll back through a shell's output"},
	}},
	{title: "Options:", rows: []helpRow{
		{[]string{"-h", "--help"}, "Print help"},
		{[]string{"-v", "--version"}, "Print version"},
	}},
}

// versionLine returns what v --version prints, for example "v 0.4.0".
//
// main calls it for --version, and helpText puts it at the top of --help.
// version is what moduleVersion returned, for example "v0.4.0".
// It is empty or "(devel)" when Go could not tell, as in go run.
func versionLine(version string) string {
	if version == "" {
		version = "(devel)"
	}
	return "v " + strings.TrimPrefix(version, "v")
}

// moduleVersion returns the version Go recorded when it built this binary.
//
// go install laststance.io/v@v0.4.0 records the tag, and go build in a checkout
// records the nearest tag plus the commit, so no release step has to edit a constant.
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return info.Main.Version
}

// helpText lays out the --help screen with bold names and bold, underlined titles.
//
// It sets no colors, so the terminal profile picks them. printHelp calls it.
func helpText(version string) string {
	title := ansi.Style{}.Bold().Underline(true)
	name := ansi.Style{}.Bold()

	var b strings.Builder
	fmt.Fprintln(&b, title.Styled(versionLine(version)))
	b.WriteString("Laststance.io\nhttps://github.com/laststance/v\n\n")
	b.WriteString("Side-by-side shells in a single terminal tab\n")

	for _, section := range helpSections {
		b.WriteString("\n" + title.Styled(section.title))
		if section.note != "" {
			b.WriteString(" " + section.note)
		}
		b.WriteString("\n")

		// Descriptions line up two spaces after the longest name in the section.
		column := 0
		for _, row := range section.rows {
			column = max(column, len(strings.Join(row.names, ", ")))
		}
		for _, row := range section.rows {
			padding := strings.Repeat(" ", column-len(strings.Join(row.names, ", ")))
			styled := make([]string, len(row.names))
			for i, n := range row.names {
				styled[i] = name.Styled(n)
			}
			fmt.Fprintf(&b, "  %s%s  %s\n", strings.Join(styled, ", "), padding, row.description)
		}
	}

	b.WriteString("\nType exit in a shell to close its pane.\nClosing the last pane returns to your prompt.\n")
	return b.String()
}

// printHelp writes the --help screen to stdout. main calls it for -h and --help.
func printHelp() {
	text := helpText(moduleVersion())
	// Pipes, files, and dumb terminals show escape sequences as garbage.
	if !term.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("TERM") == "dumb" {
		text = ansi.Strip(text)
	}
	fmt.Print(text)
}
