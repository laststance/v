package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"
)

const terminalEnter = "\x1b[?1049h\x1b[?2004h\x1b[?1004h\x1b[0m\x1b[?7s\x1b[?7l\x1b[2J"
const terminalExit = "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?1004l\x1b[?2004l\x1b[?1l\x1b[0m\x1b[?25h\x1b[?7h\x1b[?7r\x1b[?1049l"

// colorQuery asks the host terminal for its text color (OSC 10) and background color (OSC 11).
const colorQuery = "\x1b]10;?\a\x1b]11;?\a"

// colorTimeout bounds how long a host that ignores colorQuery delays the first shells.
const colorTimeout = 200 * time.Millisecond

const usage = `v — side-by-side shells

Run v in a terminal to open two shells in the current directory.
Click a pane to focus it while split, or press Ctrl+G, release it, then press one key:

  Left or Ctrl+B    Focus the pane on the left
  Right or Ctrl+F   Focus the pane on the right
  s                 Split the focused pane to its right
  - / +             Narrow / widen the focused pane
  x                 Close the focused pane
  Ctrl+G            Send a literal Ctrl+G to the shell
  Esc               Cancel

You can also type exit in a shell. Closing the last pane returns to your prompt.
In Terminal.app, drag across text while split to select and copy it. Command+V pastes.
`

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "--help" || os.Args[1] == "-h") {
		fmt.Print(usage)
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: v  (v --help for controls)")
		os.Exit(2)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "v:", err)
		os.Exit(1)
	}
}

// run owns the outer TTY for one invocation and restores it after every exit path.
func run() error {
	in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	if !term.IsTerminal(in) || !term.IsTerminal(out) {
		return errors.New("run v at an interactive terminal prompt")
	}
	columns, rows, err := term.GetSize(out)
	if err != nil {
		return err
	}
	if columns < 3 || rows < 2 {
		return errors.New("enlarge the terminal to display two panes")
	}
	m := newMux(columns, rows)
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGWINCH, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(signals)

	saved, err := term.MakeRaw(in)
	if err != nil {
		return err
	}
	defer term.Restore(in, saved)
	defer fmt.Fprint(os.Stdout, terminalExit)
	// v writes every cell itself; keep the host terminal from wrapping a full-width row.
	if _, err := io.WriteString(os.Stdout, terminalEnter+colorQuery); err != nil {
		return err
	}
	defer m.shutdown()

	input := make(chan []byte, 4)
	go func() {
		defer close(input)
		// Copy each read so the event loop owns its input even during fast pastes.
		for {
			buf := make([]byte, 8192)
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				select {
				case input <- buf[:n]:
				case <-m.done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	var decoder inputDecoder
	early, open := m.awaitColors(input, &decoder, time.After(colorTimeout))
	if !open {
		return nil
	}
	if err := m.start(); err != nil {
		return err
	}
	for _, replay := range early {
		replay()
	}

	var escapeTimeout, frame <-chan time.Time
	// A lone Escape gets 50 ms to turn out to be the start of a longer sequence.
	armEscape := func() {
		escapeTimeout = nil
		if len(decoder.pending) > 0 && !decoder.pasting {
			escapeTimeout = time.After(50 * time.Millisecond)
		}
	}
	armEscape()
	for len(m.panes) > 0 {
		// Coalesce output bursts and leave an idle screen untouched for native selection.
		if m.dirty && frame == nil {
			frame = time.After(time.Second / 60)
		}
		select {
		case keyBytes, open := <-input:
			if !open {
				return nil
			}
			decoder.feed(keyBytes, false, m.handleInput)
			armEscape()
		case <-escapeTimeout:
			escapeTimeout = nil
			decoder.feed(nil, true, m.handleInput)
		case event := <-m.events:
			m.handleOutput(event)
		case sig := <-signals:
			if sig != syscall.SIGWINCH {
				return nil
			}
			columns, rows, err := term.GetSize(out)
			if err != nil {
				return err
			}
			if columns > 0 && rows > 0 {
				m.columns, m.rows = columns, rows
				m.previous = nil
				m.layout()
			}
		case <-frame:
			frame = nil
			if err := m.draw(os.Stdout); err != nil {
				return err
			}
			m.dirty = false
		}
	}
	_, err = io.WriteString(os.Stdout, m.hostSignals())
	return err
}
