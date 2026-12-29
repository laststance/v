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
const terminalExit = mouseExit + "\x1b[0 q\x1b[?1004l\x1b[?2004l\x1b[?1l\x1b[0m\x1b[?25h\x1b[?7h\x1b[?7r\x1b[?1049l"

// colorQuery asks the host terminal for its text color (OSC 10) and background color (OSC 11).
const colorQuery = "\x1b]10;?\a\x1b]11;?\a"

// dragRest is how long the pointer has to rest in an open drag before v copies the highlight.
const dragRest = 250 * time.Millisecond

// lateColorTimeout bounds how long v waits at its end for a color reply that is still on its way.
const lateColorTimeout = 500 * time.Millisecond

// colorTimeout bounds how long a host that ignores colorQuery delays the first shells.
const colorTimeout = 200 * time.Millisecond

func main() {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "-h", "--help":
			printHelp()
			return
		case "-v", "--version":
			fmt.Println(versionLine(moduleVersion()))
			return
		}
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
	defer func() {
		exit := terminalExit
		if m.titleSaved {
			exit += titleRestore
		}
		fmt.Fprint(os.Stdout, exit)
	}()
	// v writes every cell itself; keep the host terminal from wrapping a full-width row.
	if _, err := io.WriteString(os.Stdout, terminalEnter+colorQuery); err != nil {
		return err
	}
	m.colorsDue = 2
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

	var escapeTimeout, frame, rest <-chan time.Time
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
		if m.dragMoved {
			m.dragMoved = false
			rest = time.After(dragRest)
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
			m.followDirectory()
		case <-rest:
			rest = nil
			m.copyRestingDrag()
		}
	}
	m.lateColors(input, &decoder, time.After(lateColorTimeout))
	_, err = io.WriteString(os.Stdout, m.hostSignals())
	return err
}
