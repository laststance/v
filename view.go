package main

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

const (
	// Mode 1003 also reports movement with no button down. Programs light up menu rows with it, and v
	// learns from it that a button release got lost.
	mouseEnter = "\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"
	mouseExit  = "\x1b[?1006l\x1b[?1003l\x1b[?1002l\x1b[?1000l"
	// A host that knows mode 2026 shows what comes between these two at once.
	frameStart = "\x1b[?2026h"
	frameEnd   = "\x1b[?2026l"
	// titleSave keeps the host's title from before v. titleRestore brings it back. The empty title in
	// it is for a host that cannot save one: it then makes up its own instead of keeping a pane's.
	titleSave    = "\x1b[22;0t"
	titleRestore = "\x1b]0;\a\x1b[23;0t"
)

// palette holds the SGR parameters of v's own chrome: the pane divider and the controls row.
// Every color lives here so a future theme can restyle the chrome by swapping one value.
type palette struct {
	divider string // the │ between panes, from the top row through the controls row
	prefix  string // the resting Ctrl+G cue
	key     string // a key to press while v waits for the next key
	label   string // what a key does
	message string // feedback such as "No room to split"
	history string // the position mark of a pane that shows its history
}

// quietPalette is the default look: dim grayscale text with no fill, so the chrome stays behind shell output.
// Keys and messages use the terminal's own text color, and the grays are mid-tones, so that all of it can
// be read on light and dark backgrounds.
var quietPalette = palette{
	divider: "38;5;238",
	prefix:  "38;5;245",
	key:     "1",
	label:   "38;5;245",
	message: "39",
	history: "38;5;255;48;5;238",
}

// span is a run of controls-row text drawn in one SGR style.
type span struct{ text, style string }

// spanWidth counts the terminal cells a group occupies, so a wide character in a message counts twice.
// ← and → count as one cell, which matches Terminal.app unless its ambiguous-width option is on.
func spanWidth(group []span) int {
	n := 0
	for _, s := range group {
		n += ansi.StringWidth(s.text)
	}
	return n
}

// withoutControls drops control characters, so that text from a program or an error cannot move the
// cursor of the real terminal or clear it. controls and focusedState call it.
func withoutControls(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}

// controls lists the controls-row groups that draw shows from the second column.
// While split, the row rests on a minimal Ctrl+G cue; after Ctrl+G it names the keys
// that act next, and a message replaces both until the next command. A single shell shows
// the row only while v waits for a key or has a message. draw keeps or drops each group whole.
func (m *mux) controls() [][]span {
	style := quietPalette
	split := len(m.panes) > 1
	if split && m.rows == 1 {
		return nil
	}
	var groups [][]span
	switch {
	case m.message != "":
		// Shorten a long message instead of dropping it, so the row still says what happened.
		room := m.columns - 1
		if message := ansi.Truncate(withoutControls(m.message), max(0, room), ""); message != "" {
			groups = append(groups, []span{{message, style.message}})
		}
	case m.awaiting:
		// A narrow window drops keys from the end, so the wheel's stand-in comes last.
		bindings := [][2]string{{"←/→", "focus"}, {"s", "split"}, {"-/+", "width"}, {"x", "close"}, {"↑/↓", "scroll"}}
		if !split {
			// Focus and width keys do nothing for a single shell.
			bindings = [][2]string{{"s", "split"}, {"x", "close"}, {"↑/↓", "scroll"}}
		}
		gap := ""
		for _, b := range bindings {
			groups = append(groups, []span{{gap, style.label}, {b[0], style.key}, {" " + b[1], style.label}})
			gap = "  "
		}
	case split:
		groups = append(groups, []span{{"Ctrl+G", style.prefix}})
	default:
		return nil
	}
	return groups
}

// hostSignals takes what the host terminal should do besides drawing: copy text (OSC 52) and ring.
// draw sends it with each frame, and run sends what is left when the last pane closes.
func (m *mux) hostSignals() string {
	signals := ""
	if m.pendingOSC52 != "" {
		signals = osc52Copy(m.pendingOSC52)
		m.pendingOSC52 = ""
	}
	if m.bell {
		signals += "\a"
		m.bell = false
	}
	return signals
}

// focusedState gives the host what belongs to the focused pane besides its text: the window title, the
// cursor shape, and a request for the host's colors when one is due. It is empty when nothing changed.
// draw sends it with each frame.
func (m *mux) focusedState() string {
	p, state := m.panes[m.active], ""
	if title := withoutControls(strings.ToValidUTF8(p.title, "")); title != m.title {
		if !m.titleSaved {
			m.titleSaved = true
			state += titleSave
		}
		m.title = title
		state += ansi.SetIconNameWindowTitle(title)
	}
	if shape := p.cursorShape(); shape != m.cursorShape {
		m.cursorShape = shape
		state += ansi.SetCursorStyle(shape)
	}
	if m.askColors {
		m.askColors, m.colorsDue = false, m.colorsDue+2
		state += colorQuery
	}
	return state
}

// exitSequence gives the host terminal back as it was. run prints it on every way out.
func (m *mux) exitSequence() string {
	exit := terminalExit
	// A shell may set its cursor shape only once, when it starts, so leave it alone if v never changed it.
	if m.cursorShape != 0 {
		exit += ansi.SetCursorStyle(0)
	}
	if m.titleSaved {
		exit += titleRestore
	}
	return exit
}

// historyMark says how far up a pane's view is, as "[rows up/rows kept]". It is empty when the pane
// shows its latest output, or is too narrow.
func historyMark(p *pane) string {
	offset := p.screen.ScrollOffset()
	mark := fmt.Sprintf("[%d/%d]", offset, p.screen.ScrollbackLen())
	if offset == 0 || len(mark) > p.screen.Width() {
		return ""
	}
	return fmt.Sprintf("\x1b[%dG\x1b[%sm%s\x1b[0m", p.offset+p.screen.Width()-len(mark)+1, quietPalette.history, mark)
}

// mayDrawNarrower reports whether a host may draw a row in fewer cells than v counts, which would leave
// old text at its end. Terminals disagree only about wide and combined characters.
func mayDrawNarrower(row string) bool {
	for _, r := range row {
		switch {
		case r < 0x300, r >= 0x2500 && r <= 0x259f, r >= 0x2800 && r <= 0x28ff:
			// Latin text, borders, blocks, and Braille graphs are one cell everywhere.
		case r == 'ﾞ', r == 'ﾟ', unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf), ansi.StringWidth(string(r)) != 1:
			return true
		}
	}
	return false
}

// draw updates changed rows and positions the hardware cursor inside the focused shell.
func (m *mux) draw(out io.Writer) error {
	style := quietPalette
	lines := make([]strings.Builder, m.rows)
	height := m.height()
	for _, p := range m.panes {
		if !p.visible {
			continue
		}
		// Each emulator renders its own attributes, Unicode cells, and alternate screen.
		for y, content := range strings.Split(renderPane(p, m.selection), "\n") {
			if y >= height {
				break
			}
			if p.offset > 0 {
				fmt.Fprintf(&lines[y], "\x1b[%dG\x1b[%sm│\x1b[0m", p.offset, style.divider)
			}
			lines[y].WriteString(content)
			if y == 0 {
				lines[y].WriteString(historyMark(p))
			}
		}
	}
	end := 0
	if groups := m.controls(); groups != nil {
		// Overlay only the composed frame so the single shell keeps updating underneath.
		row := &lines[m.rows-1]
		row.Reset()
		row.WriteByte(' ')
		end = 1
		// Keep or drop each group whole so a narrow window never shows half a key.
		for _, g := range groups {
			n := spanWidth(g)
			if end+n > m.columns {
				break
			}
			for _, s := range g {
				fmt.Fprintf(row, "\x1b[%sm%s\x1b[0m", s.style, s.text)
			}
			end += n
		}
		// The other rows fill every cell. This one has to clear what the last frame left after the text.
		if end < m.columns {
			row.WriteString("\x1b[K")
		}
	}
	if height < m.rows {
		// Carry each divider through the reserved controls row, leaving a blank cell after the text.
		row := &lines[m.rows-1]
		for _, p := range m.panes {
			if p.visible && p.offset > 0 && p.offset-1 > end {
				fmt.Fprintf(row, "\x1b[%dG\x1b[%sm│\x1b[0m", p.offset, style.divider)
			}
		}
	}

	var changes strings.Builder
	next := make([]string, len(lines))
	for y := range lines {
		next[y] = lines[y].String()
		if y >= len(m.previous) || next[y] != m.previous[y] {
			fmt.Fprintf(&changes, "\x1b[%d;1H", y+1)
			// Clearing a row first can show it blank for a moment, so do that only when it may matter.
			if mayDrawNarrower(next[y]) {
				changes.WriteString("\x1b[2K")
			}
			changes.WriteString(next[y])
		}
	}
	m.previous = next
	p := m.panes[m.active]
	pos := p.screen.CursorPosition()
	cursor := fmt.Sprintf("\x1b[%d;%dH", pos.Y+1, p.offset+pos.X+1)
	if p.cursorKeys {
		cursor += "\x1b[?1h"
	} else {
		cursor += "\x1b[?1l"
	}
	// The cursor belongs to the latest output, which a pane that shows its history does not show.
	if !p.screen.CursorHidden() && p.screen.ScrollOffset() == 0 {
		cursor += "\x1b[?25h"
	}
	// A lone shell keeps the terminal's native selection; a lone app that asks for the mouse gets it.
	// When the other pane closes during a drag, v still needs the rest of that drag.
	dragging := m.selection != nil && m.selection.active
	wantMouse := m.splitVisible() || p.capturesMouse() || dragging
	mouse := ""
	if wantMouse != m.mouseTracking {
		if wantMouse {
			mouse = mouseEnter
		} else {
			mouse = mouseExit
		}
	}
	signals := m.focusedState() + m.hostSignals()
	if changes.Len() == 0 && cursor == m.cursor && mouse == "" && signals == "" {
		return nil
	}
	m.cursor = cursor
	if _, err := io.WriteString(out, frameStart+"\x1b[?25l"+changes.String()+mouse+cursor+signals+frameEnd); err != nil {
		return err
	}
	m.mouseTracking = wantMouse
	return nil
}
