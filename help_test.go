package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

// TestMain lets this test binary stand in for v, so tests can check real flags, output, and exit codes.
func TestMain(m *testing.M) {
	// vCommand sets this variable; a normal go test run does not.
	if os.Getenv("V_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// vCommand returns a command that runs v with args in a terminal that supports styles.
func vCommand(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "V_TEST_RUN_MAIN=1", "TERM=xterm-256color")
	return cmd
}

// terminalOutput runs cmd in a new terminal and returns everything it printed there.
func terminalOutput(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	terminal, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	// Linux reports an error instead of EOF when the command exits, so only the text matters.
	out, _ := io.ReadAll(terminal)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestVersionFlagsPrintNameAndVersion(t *testing.T) {
	for _, flag := range []string{"-v", "--version"} {
		// Act
		out, err := vCommand(flag).Output()

		// Assert
		if err != nil || !regexp.MustCompile(`^v \S+\n$`).Match(out) {
			t.Errorf("v %s printed %q, error %v", flag, out, err)
		}
	}
}

func TestVersionDropsTheTagPrefixAndNamesUnversionedBuilds(t *testing.T) {
	for recorded, want := range map[string]string{
		"v0.4.0":  "v 0.4.0",
		"(devel)": "v (devel)",
		"":        "v (devel)",
	} {
		// Act
		got := versionLine(recorded)

		// Assert
		if got != want {
			t.Errorf("version %q printed as %q, want %q", recorded, got, want)
		}
	}
}

func TestHelpShowsVersionControlsMouseAndOptionsInAlignedColumns(t *testing.T) {
	// Arrange
	const want = `v 0.4.0
Laststance.io
https://github.com/laststance/v

Side-by-side shells in a single terminal tab

Usage:
  v  Open two shells in the current directory

Controls: press Ctrl+G, release it, then press one key
  Left, Ctrl+B   Focus the pane on the left
  Right, Ctrl+F  Focus the pane on the right
  Up, Down       Page through what scrolled off
  s              Split the focused pane to its right
  -, +           Narrow or widen the focused pane
  x              Close the focused pane and its running job
  Ctrl+G         Send a literal Ctrl+G to the shell
  Esc            Cancel without doing anything

Mouse: while split
  Click  Focus a pane
  Drag   Select text and copy it; Command+V pastes
  Wheel  Scroll back through a shell's output

Options:
  -h, --help     Print help
  -v, --version  Print version

Type exit in a shell to close its pane.
Closing the last pane returns to your prompt.
`

	// Act
	got := ansi.Strip(helpText("v0.4.0"))

	// Assert
	if got != want {
		t.Fatalf("help screen:\n%s\nwant:\n%s", got, want)
	}
}

func TestHelpDoesNotWrapInHalfOfA120ColumnSplit(t *testing.T) {
	// Act
	lines := strings.Split(ansi.Strip(helpText("v0.4.0")), "\n")

	// Assert
	for _, line := range lines {
		if len(line) > 59 {
			t.Errorf("%d columns: %q", len(line), line)
		}
	}
}

func TestHelpIsStyledInATerminal(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		// Act
		out := terminalOutput(t, vCommand(flag))

		// Assert
		for _, want := range []string{
			"\x1b[1;4mOptions:\x1b[m\r\n",
			"  \x1b[1m-v\x1b[m, \x1b[1m--version\x1b[m  Print version\r\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("v %s lacks %q in %q", flag, want, out)
			}
		}
	}
}

func TestHelpHasNoEscapeSequencesInAPipeOrDumbTerminal(t *testing.T) {
	// Arrange
	dumb := vCommand("--help")
	dumb.Env = append(dumb.Env, "TERM=dumb")

	// Act
	piped, err := vCommand("--help").Output()
	if err != nil {
		t.Fatal(err)
	}
	inDumb := terminalOutput(t, dumb)

	// Assert
	for where, out := range map[string]string{"pipe": string(piped), "dumb terminal": inDumb} {
		if !strings.Contains(out, "Print version") || strings.Contains(out, "\x1b") {
			t.Errorf("help in a %s: %q", where, out)
		}
	}
}

func TestUnknownOptionPointsToHelpAndFails(t *testing.T) {
	// Act
	_, err := vCommand("--nope").Output()

	// Assert
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(exit.Stderr), "v --help") {
		t.Fatalf("v --nope: %v", err)
	}
}
