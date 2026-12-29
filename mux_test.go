package main

import (
	"bytes"
	"fmt"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func TestLastShellReclaimsTheControlsRowAfterCloseOrExit(t *testing.T) {
	// Arrange
	m := newMux(81, 4)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	original := m.panes[0]
	outer := cvt.NewEmulator(81, 4)
	defer outer.Close()
	var keys inputDecoder
	drawBottomRow := func() string {
		t.Helper()
		if err := m.draw(outer); err != nil {
			t.Fatal(err)
		}
		rows := strings.Split(outer.String(), "\n")
		if len(rows) != 4 {
			t.Fatalf("wanted four rendered rows, got %q", rows)
		}
		return strings.TrimSpace(rows[3])
	}
	assertSize := func(p *pane, wantRows, wantCols int) {
		t.Helper()
		rows, cols, err := pty.Getsize(p.master)
		if err != nil {
			t.Fatal(err)
		}
		if rows != wantRows || cols != wantCols {
			t.Errorf("shell PTY is %dx%d, want %dx%d (rows x columns)", rows, cols, wantRows, wantCols)
		}
	}
	assertOriginalFillsWindow := func() {
		t.Helper()
		assertSize(original, 4, 81)
		m.handleOutput(paneEvent{pane: original, output: []byte("\x1b[4;1Hlast row")})
		if row := drawBottomRow(); row != "last row" {
			t.Errorf("bottom row displays %q, want original shell output %q", row, "last row")
		}
	}
	if row := drawBottomRow(); !strings.HasPrefix(row, "Ctrl+G") {
		t.Fatalf("initial bottom row displays %q, want split controls", row)
	}

	// Act: close the right shell with the keyboard.
	keys.feed([]byte("\a\x1b[C\ax"), false, m.handleInput)

	// Assert
	assertOriginalFillsWindow()

	// Act: split the surviving shell again.
	keys.feed([]byte("\as"), false, m.handleInput)

	// Assert
	if row := drawBottomRow(); !strings.HasPrefix(row, "Ctrl+G") {
		t.Fatalf("bottom row after splitting displays %q, want split controls", row)
	}
	assertSize(original, 3, 40)
	assertSize(m.panes[1], 3, 40)

	// Act: the new shell exits on its own.
	m.handleOutput(paneEvent{pane: m.panes[1], exited: true})

	// Assert
	assertOriginalFillsWindow()
}

func TestRepeatedSplitsLeaveOneCtrlGFooterOnTheBottomRow(t *testing.T) {
	// Arrange
	m := newMux(100, 8)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	outer := cvt.NewEmulator(100, 8)
	defer outer.Close()
	outer.Write([]byte(terminalEnter))
	draw := func() {
		t.Helper()
		var output bytes.Buffer
		if err := m.draw(&output); err != nil {
			t.Fatal(err)
		}
		outer.Write(output.Bytes())
	}
	draw()

	// Act: split three times, drawing each incremental frame into the same terminal.
	for range 3 {
		m.handleInput(splitPane, nil)
		draw()
	}

	// Assert
	screen := outer.String()
	bottom := strings.Split(screen, "\n")[7]
	if got := strings.Count(screen, "Ctrl+G"); got != 1 {
		t.Errorf("screen contains Ctrl+G %d times, want 1: %q", got, screen)
	}
	if !strings.Contains(bottom, "Ctrl+G") {
		t.Errorf("bottom row does not contain the remaining Ctrl+G footer: %q", bottom)
	}
	if strings.Contains(bottom, "for keys") {
		t.Errorf("bottom row contains the removed resting hint: %q", bottom)
	}
}

func TestTerminalEnterDisablesHostAutowrap(t *testing.T) {
	// Arrange
	outer := cvt.NewEmulator(10, 3)
	defer outer.Close()
	outer.Write([]byte(terminalEnter))

	// Act: write one more cell than the host width.
	outer.Write([]byte("abcdefghijk"))

	// Assert: autowrap stays off, so the eleventh cell replaces the last cell instead of wrapping.
	rows := strings.Split(outer.String(), "\n")
	if got := rows[0]; got != "abcdefghik" {
		t.Errorf("first row displays %q, want %q", got, "abcdefghik")
	}
	if got := rows[1]; got != "" {
		t.Errorf("second row displays %q, want no wrapped cell", got)
	}
}

func TestNarrowShellShowsSplitErrorUntilTheNextKey(t *testing.T) {
	// Arrange
	m := newMux(8, 4)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	var keys inputDecoder
	keys.feed([]byte("\ax"), false, m.handleInput)
	p := m.panes[0]
	m.handleOutput(paneEvent{pane: p, output: []byte("\x1b[4;1Hprompt")})
	outer := cvt.NewEmulator(8, 4)
	defer outer.Close()
	assertBottomRow := func(want string) {
		t.Helper()
		// The event loop only draws dirty frames, even when the shell has echo disabled.
		if m.dirty {
			if err := m.draw(outer); err != nil {
				t.Fatal(err)
			}
			m.dirty = false
		}
		lines := strings.Split(outer.String(), "\n")
		if got := strings.TrimSpace(lines[len(lines)-1]); got != want {
			t.Errorf("bottom row displays %q, want %q", got, want)
		}
	}
	assertBottomRow("prompt")

	// Act
	keys.feed([]byte("\a"), false, m.handleInput)
	// An 8-column window has room for the prefix but not a whole key and its label.
	assertBottomRow("s split")
	keys.feed([]byte("s"), false, m.handleInput)

	// Assert
	assertBottomRow("No room")
	rows, cols, err := pty.Getsize(p.master)
	if err != nil || rows != 4 || cols != 8 {
		t.Fatalf("shell PTY with error visible is %dx%d, want 4x8, error %v", rows, cols, err)
	}
	m.handleOutput(paneEvent{pane: p, output: []byte("\x1b[4;1Hready!")})
	assertBottomRow("No room")
	keys.feed([]byte("z"), false, m.handleInput)
	assertBottomRow("ready!")
}

func TestClosingARightHandSplitRestoresTheOriginalShellAndItsWidth(t *testing.T) {
	// Arrange
	m := newMux(81, 16)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	left, right := m.panes[0], m.panes[1]

	// Act
	m.handleInput(splitPane, nil)
	if len(m.panes) != 3 || m.active != 1 {
		t.Fatalf("new split should be focused between the original shells")
	}
	m.handleInput(widenPane, nil)
	if width := m.panes[1].screen.Width(); width != 23 {
		t.Fatalf("widened middle pane has %d columns, want 23", width)
	}
	m.handleInput(narrowPane, nil)
	m.handleInput(closePane, nil)

	// Assert
	if len(m.panes) != 2 || m.active != 0 || m.panes[0] != left || m.panes[1] != right {
		t.Fatal("closing the split replaced an original shell or moved focus away from the left shell")
	}
	if left.screen.Width() != 40 || right.screen.Width() != 40 {
		t.Fatalf("restored widths are %d and %d, want 40 each", left.screen.Width(), right.screen.Width())
	}
}

func TestWideCharactersAndTheCursorStayInsideTheirRespectivePanes(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(10, 3), visible: true}
	right := &pane{screen: cvt.NewEmulator(10, 3), visible: true, offset: 11}
	m := &mux{columns: 21, rows: 4, active: 1, panes: []*pane{left, right}}
	left.screen.WriteString("\x1b[31m日本\x1b[0m")
	right.screen.WriteString("R")
	var output bytes.Buffer
	outer := cvt.NewEmulator(21, 4)

	// Act
	if err := m.draw(&output); err != nil {
		t.Fatal(err)
	}
	outer.Write(output.Bytes())

	// Assert
	for column, want := range map[int]string{0: "日", 2: "本", 10: "│", 11: "R"} {
		if got := outer.CellAt(column, 0).Content; got != want {
			t.Errorf("column %d displays %q, want %q", column, got, want)
		}
	}
	if pos := outer.CursorPosition(); pos.X != 12 || pos.Y != 0 {
		t.Fatalf("cursor is at %v, want column 12 on row 0", pos)
	}
}

func TestDividerReachesTheBottomRowWhileCtrlGRevealsTheNextKeys(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(70, 3), visible: true}
	right := &pane{screen: cvt.NewEmulator(71, 3), visible: true, offset: 71}
	m := &mux{columns: 142, rows: 4, panes: []*pane{left, right}}
	outer := cvt.NewEmulator(142, 4)
	defer outer.Close()
	var keys inputDecoder
	drawBottomRow := func() string {
		t.Helper()
		var output bytes.Buffer
		if err := m.draw(&output); err != nil {
			t.Fatal(err)
		}
		outer.Write(output.Bytes())
		return strings.TrimRight(strings.Split(outer.String(), "\n")[3], " ")
	}
	resting := " Ctrl+G" + strings.Repeat(" ", 63) + "│"
	if got := drawBottomRow(); got != resting {
		t.Fatalf("resting bottom row displays %q, want %q", got, resting)
	}

	// Act: press Ctrl+G.
	keys.feed([]byte("\a"), false, m.handleInput)

	// Assert
	awaiting := " ←/→ focus  s split  -/+ width  x close  ↑/↓ scroll" + strings.Repeat(" ", 19) + "│"
	if got := drawBottomRow(); got != awaiting {
		t.Errorf("bottom row after Ctrl+G displays %q, want %q", got, awaiting)
	}

	// Act: press Esc instead of a command key.
	keys.feed([]byte("\x1b"), true, m.handleInput)

	// Assert
	if got := drawBottomRow(); got != resting {
		t.Errorf("bottom row after Esc displays %q, want the resting cue %q", got, resting)
	}
}

// Value: protects=split-mode feedback is cut to the width; fails_when=message dropped or overruns;
// why_new=only the single-shell message path was covered; seam=none; no_claim=message wording
func TestSplitErrorIsCutToTheWindowWidth(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(8, 3), visible: true}
	right := &pane{screen: cvt.NewEmulator(8, 3), visible: true, offset: 9}
	m := &mux{columns: 17, rows: 4, panes: []*pane{left, right}}
	outer := cvt.NewEmulator(17, 4)
	defer outer.Close()
	var output bytes.Buffer

	// Act: press Ctrl+G then s on a pane too narrow to split.
	var keys inputDecoder
	keys.feed([]byte("\as"), false, m.handleInput)
	if err := m.draw(&output); err != nil {
		t.Fatal(err)
	}
	outer.Write(output.Bytes())

	// Assert
	want := " No room to split"
	if got := strings.TrimRight(strings.Split(outer.String(), "\n")[3], " "); got != want {
		t.Errorf("bottom row displays %q, want %q", got, want)
	}
}

// Value: protects=a lone shell's Ctrl+G row lists only keys that work and vanishes on Esc; fails_when=focus/width keys shown or row stays;
// why_new=narrow test shows only the first whole group; seam=none; no_claim=colors
func TestSingleShellCtrlGListsOnlyUsableKeysUntilEsc(t *testing.T) {
	// Arrange
	only := &pane{screen: cvt.NewEmulator(40, 4), visible: true}
	m := &mux{columns: 40, rows: 4, panes: []*pane{only}}
	outer := cvt.NewEmulator(40, 4)
	defer outer.Close()
	var keys inputDecoder
	drawBottomRow := func() string {
		t.Helper()
		var output bytes.Buffer
		if err := m.draw(&output); err != nil {
			t.Fatal(err)
		}
		outer.Write(output.Bytes())
		return strings.TrimRight(strings.Split(outer.String(), "\n")[3], " ")
	}

	// Act: press Ctrl+G.
	keys.feed([]byte("\a"), false, m.handleInput)

	// Assert
	if got, want := drawBottomRow(), " s split  x close  ↑/↓ scroll"; got != want {
		t.Errorf("bottom row after Ctrl+G displays %q, want %q", got, want)
	}

	// Act: press Esc.
	keys.feed([]byte("\x1b"), true, m.handleInput)

	// Assert
	if got := drawBottomRow(); got != "" {
		t.Errorf("bottom row after Esc displays %q, want it blank", got)
	}
}

// Value: protects=a one-row split window gives its only row to the shells; fails_when=controls overwrite the row;
// why_new=no test had rows==1 with panes; seam=none; no_claim=other heights
func TestOneRowSplitWindowKeepsShellOutputAndDividerInsteadOfControls(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(10, 1), visible: true}
	right := &pane{screen: cvt.NewEmulator(10, 1), visible: true, offset: 11}
	left.screen.WriteString("A")
	right.screen.WriteString("B")
	m := &mux{columns: 21, rows: 1, panes: []*pane{left, right}}
	outer := cvt.NewEmulator(21, 1)
	defer outer.Close()
	var output bytes.Buffer

	// Act
	if err := m.draw(&output); err != nil {
		t.Fatal(err)
	}
	outer.Write(output.Bytes())

	// Assert
	if got, want := strings.TrimRight(outer.String(), " "), "A         │B"; got != want {
		t.Errorf("only row displays %q, want %q", got, want)
	}
}

// Value: protects=dividers touching or under the footer text stay off the bottom row, later ones stay; fails_when=boundary/loop off by one;
// why_new=only one divider far from the text was covered; seam=none; no_claim=colors
func TestOnlyDividersWithABlankCellAfterTheFooterReachTheBottomRow(t *testing.T) {
	cases := []struct {
		name      string
		leftWidth int
		want      string
	}{
		{
			name:      "divider right after the footer text is left out",
			leftWidth: 7,
			want:      " Ctrl+G" + strings.Repeat(" ", 22) + "│",
		},
		{
			name:      "divider one blank cell after the footer text is drawn",
			leftWidth: 8,
			want:      " Ctrl+G" + strings.Repeat(" ", 1) + "│" + strings.Repeat(" ", 21) + "│",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			first := &pane{screen: cvt.NewEmulator(tc.leftWidth, 3), visible: true}
			second := &pane{screen: cvt.NewEmulator(21, 3), visible: true, offset: tc.leftWidth + 1}
			third := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: tc.leftWidth + 23}
			m := &mux{columns: tc.leftWidth + 43, rows: 4, panes: []*pane{first, second, third}}
			outer := cvt.NewEmulator(m.columns, 4)
			defer outer.Close()
			var output bytes.Buffer

			// Act
			if err := m.draw(&output); err != nil {
				t.Fatal(err)
			}
			outer.Write(output.Bytes())

			// Assert
			if got := strings.TrimRight(strings.Split(outer.String(), "\n")[3], " "); got != tc.want {
				t.Errorf("bottom row displays %q, want %q", got, tc.want)
			}
		})
	}
}

// Value: protects=no message text can send control bytes to the real terminal through the controls row;
// fails_when=controls() passes message bytes through unfiltered; why_new=the control-character guard has no other test;
// seam=none; no_claim=no current message source carries shell-written text (split errors read "fork/exec /bin/sh: ...")
func TestControlsRowNeverPassesControlCharactersFromAMessage(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(40, 3), visible: true}
	right := &pane{screen: cvt.NewEmulator(40, 3), visible: true, offset: 41}
	m := &mux{columns: 81, rows: 4, panes: []*pane{left, right}}
	m.message = "chdir /tmp/\x1b[2Jx: no such file or directory"
	var output bytes.Buffer

	// Act
	if err := m.draw(&output); err != nil {
		t.Fatal(err)
	}

	// Assert
	if bytes.Contains(output.Bytes(), []byte("\x1b[2J")) {
		t.Fatalf("frame passes the message's clear-screen sequence to the terminal: %q", output.String())
	}
	outer := cvt.NewEmulator(81, 4)
	defer outer.Close()
	outer.Write(output.Bytes())
	want := " chdir /tmp/[2Jx: no such file or directory"
	if got := strings.TrimRight(strings.Split(outer.String(), "\n")[3], " "); got != want {
		t.Errorf("bottom row displays %q, want %q", got, want)
	}
}

func TestClickingAPaneMovesFocusAndHardwareCursorAcrossSplits(t *testing.T) {
	// Arrange: three panes across 62 columns (20 + │ + 20 + │ + 20), 4 rows (3 shell + 1 footer).
	first := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	second := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	third := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 42}
	first.screen.WriteString("L")
	second.screen.WriteString("M")
	third.screen.WriteString("R")
	m := &mux{columns: 62, rows: 4, active: 0, panes: []*pane{first, second, third}}
	outer := cvt.NewEmulator(62, 4)
	defer outer.Close()
	var keys inputDecoder
	draw := func() {
		t.Helper()
		var out bytes.Buffer
		if err := m.draw(&out); err != nil {
			t.Fatal(err)
		}
		outer.Write(out.Bytes())
	}
	draw()

	// Act: left-click inside the rightmost pane (1-based col 50, row 2).
	keys.feed([]byte("\x1b[<0;50;2M\x1b[<0;50;2m"), false, m.handleInput)
	draw()

	// Assert
	if m.active != 2 {
		t.Fatalf("active pane is %d, want 2", m.active)
	}
	if pos := outer.CursorPosition(); pos.X != 43 || pos.Y != 0 {
		t.Fatalf("cursor moved to %v, want column 43 on row 0", pos)
	}

	// Act: click inside the middle pane via legacy X10 report (1-based col 25, row 1).
	keys.feed([]byte{'\x1b', '[', 'M', 32 + 0, 32 + 25, 32 + 1, '\x1b', '[', 'M', 32 + 3, 32 + 25, 32 + 1}, false, m.handleInput)
	draw()

	// Assert
	if m.active != 1 {
		t.Fatalf("active pane is %d, want 1", m.active)
	}
	if pos := outer.CursorPosition(); pos.X != 22 || pos.Y != 0 {
		t.Fatalf("cursor moved to %v, want column 22 on row 0", pos)
	}

	// Act: clicking a divider (1-based col 21), the controls row (row 4), a wheel tick,
	// or a stray release over the left pane must keep focus on pane 1.
	keys.feed([]byte("\x1b[<0;21;2M\x1b[<0;5;4M\x1b[<64;5;2M\x1b[<0;5;2m"), false, m.handleInput)

	// Assert
	if m.active != 1 {
		t.Fatalf("active pane changed to %d after non-pane click/wheel/release, want 1", m.active)
	}

	// Act: press Ctrl+G then click the left pane to cancel awaiting and move focus.
	keys.feed([]byte("\a"), false, m.handleInput)
	if !m.awaiting {
		t.Fatal("expected Ctrl+G to enter awaiting state")
	}
	keys.feed([]byte("\x1b[<0;5;2M\x1b[<0;5;2m"), false, m.handleInput)
	draw()

	// Assert
	if m.active != 0 || m.awaiting {
		t.Fatalf("active=%d awaiting=%v, want active=0 awaiting=false", m.active, m.awaiting)
	}
	if pos := outer.CursorPosition(); pos.X != 1 || pos.Y != 0 {
		t.Fatalf("cursor moved to %v, want column 1 on row 0", pos)
	}
	if got := strings.TrimSpace(strings.Split(outer.String(), "\n")[3]); !strings.HasPrefix(got, "Ctrl+G") {
		t.Fatalf("bottom row displays %q, want resting Ctrl+G footer", got)
	}
}

func TestDraggingAcrossShellTextSelectsAndCopiesIt(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	left.screen.WriteString("copy-target")
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	outer := cvt.NewEmulator(41, 4)
	defer outer.Close()
	var keys inputDecoder
	var frame bytes.Buffer
	if err := m.draw(&frame); err != nil {
		t.Fatal(err)
	}
	outer.Write(frame.Bytes())
	frame.Reset()

	// Act: drag left-to-right over the four cells containing "copy".
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;4;1M\x1b[<0;4;1m"), false, m.handleInput)
	if err := m.draw(&frame); err != nil {
		t.Fatal(err)
	}
	outer.Write(frame.Bytes())

	// Assert
	if !strings.Contains(mouseEnter, "\x1b[?1002h") {
		t.Errorf("mouseEnter %q does not enable button-motion tracking", mouseEnter)
	}
	wantCopy := "\x1b]52;c;Y29weQ==\a" // OSC 52: base64("copy")
	if !strings.Contains(frame.String(), wantCopy) {
		t.Errorf("drag release frame %q does not copy %q", frame.String(), "copy")
	}
	if copied != "copy" {
		t.Errorf("drag release copied %q to the system clipboard, want %q", copied, "copy")
	}
	for x := range 4 {
		cell := outer.CellAt(x, 0)
		if cell == nil {
			t.Fatalf("outer screen has no cell at column %d", x)
		}
		if cell.Style.Attrs&uv.AttrReverse == 0 {
			t.Errorf("column %d is not highlighted as selected", x)
		}
	}
	if cell := outer.CellAt(4, 0); cell != nil && cell.Style.Attrs&uv.AttrReverse != 0 {
		t.Errorf("column 4 outside the drag is highlighted")
	}
}

func TestDraggingBackwardsAcrossLinesCopiesTextInReadingOrder(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	left.screen.WriteString("abc\r\ndef")
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	var keys inputDecoder

	// Act: drag backwards from "f" (1-based col 3, row 2) to "b" (col 2, row 1).
	keys.feed([]byte("\x1b[<0;3;2M\x1b[<32;2;1M\x1b[<0;2;1m"), false, m.handleInput)

	// Assert
	if copied != "bc\ndef" {
		t.Errorf("backward multi-line drag copied %q, want %q", copied, "bc\ndef")
	}
}

func TestDraggingAcrossWideCharactersCopiesWholeGlyphs(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	left.screen.WriteString("日本語")
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	var keys inputDecoder

	// Act: drag from the second cell of 日 through the second cell of 本.
	keys.feed([]byte("\x1b[<0;2;1M\x1b[<32;4;1M\x1b[<0;4;1m"), false, m.handleInput)

	// Assert
	if copied != "日本" {
		t.Errorf("wide-character drag copied %q, want %q", copied, "日本")
	}
	var frame bytes.Buffer
	if err := m.draw(&frame); err != nil {
		t.Fatal(err)
	}
	outer := cvt.NewEmulator(41, 4)
	defer outer.Close()
	outer.Write(frame.Bytes())
	for _, x := range []int{0, 2} {
		cell := outer.CellAt(x, 0)
		if cell == nil {
			t.Fatalf("outer screen has no cell at column %d", x)
		}
		if cell.Style.Attrs&uv.AttrReverse == 0 {
			t.Errorf("wide glyph starting at column %d is not highlighted as selected", x)
		}
	}
}

func TestDraggingBeyondPaneEdgeClampsSelectionToOriginatingPane(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	left.screen.WriteString("abcdefghijklmnopqrst")
	right.screen.WriteString("RIGHT")
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	var keys inputDecoder

	// Act: start in the left pane and drag deep into the right pane.
	keys.feed([]byte("\x1b[<0;6;1M\x1b[<32;31;1M\x1b[<0;31;1m"), false, m.handleInput)

	// Assert
	if copied != "fghijklmnopqrst" {
		t.Errorf("cross-pane drag copied %q, want only the left pane text %q", copied, "fghijklmnopqrst")
	}
}

func TestClickingWithoutDraggingDoesNotCopyOrLeaveSelection(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	left.screen.WriteString("copy-target")
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	var keys inputDecoder

	// Act: press and release in the same cell without drag motion.
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<0;1;1m"), false, m.handleInput)

	// Assert
	if copied != "" {
		t.Errorf("plain click copied %q, want clipboard unchanged", copied)
	}
	if m.selection != nil {
		t.Errorf("plain click left selection state %#v", m.selection)
	}
	if m.pendingOSC52 != "" {
		t.Errorf("plain click queued OSC 52 text %q", m.pendingOSC52)
	}
}

func TestDraggingInMouseEnabledChildForwardsMotionInsteadOfSelecting(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 41, mouseButton: true, mouseSGR: true}
	copied := ""
	m := &mux{columns: 81, rows: 6, active: 1, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	var keys inputDecoder

	// Act: drag inside the already-focused, mouse-aware right pane.
	keys.feed([]byte("\x1b[<0;46;3M\x1b[<32;49;3M\x1b[<0;49;3m"), false, m.handleInput)

	// Assert
	want := "\x1b[<0;5;3M\x1b[<32;8;3M\x1b[<0;8;3m"
	if got := right.queued.String(); got != want {
		t.Errorf("mouse-aware child received %q, want %q", got, want)
	}
	if copied != "" {
		t.Errorf("mouse-aware child drag copied %q, want no selection copy", copied)
	}
	if m.selection != nil {
		t.Errorf("mouse-aware child drag left selection state %#v", m.selection)
	}
}

func TestMouseReportingFollowsSplitStateAndDisablesOnSinglePane(t *testing.T) {
	// Arrange
	m := newMux(81, 6)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	drawBytes := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := m.draw(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	// Act & Assert: first split frame enables SGR mouse reporting once.
	first := drawBytes()
	if !strings.Contains(first, mouseEnter) {
		t.Fatalf("initial split frame did not enable mouse reporting: %q", first)
	}
	m.handleOutput(paneEvent{pane: m.panes[0], output: []byte("hello")})
	second := drawBytes()
	if strings.Contains(second, mouseEnter) {
		t.Fatalf("subsequent split frame re-emitted mouse reporting: %q", second)
	}

	// Act & Assert: closing down to one pane disables mouse reporting.
	m.handleInput(closePane, nil)
	single := drawBytes()
	if !strings.Contains(single, mouseExit) {
		t.Fatalf("single-pane frame did not disable mouse reporting: %q", single)
	}

	// Act & Assert: splitting again re-enables mouse reporting.
	m.handleInput(splitPane, nil)
	resplit := drawBytes()
	if !strings.Contains(resplit, mouseEnter) {
		t.Fatalf("re-split frame did not re-enable mouse reporting: %q", resplit)
	}

	// Assert: terminal exit always disables mouse reporting unconditionally.
	if !strings.Contains(terminalExit, mouseExit) {
		t.Fatalf("terminalExit %q does not disable mouse reporting", terminalExit)
	}
}

func TestChildMouseAndFocusEventsForwardOnlyWhenOptedIn(t *testing.T) {
	// Arrange: left is a plain shell (no mouse/focus modes), right opts into SGR mouse and focus events.
	left := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 41}
	right.screen.SetCallbacks(cvt.Callbacks{
		EnableMode:  func(mode ansi.Mode) { right.noteMode(mode, true) },
		DisableMode: func(mode ansi.Mode) { right.noteMode(mode, false) },
	})
	right.screen.WriteString("\x1b[?1000h\x1b[?1006h\x1b[?1004h")
	m := &mux{columns: 81, rows: 6, active: 0, panes: []*pane{left, right}}
	var keys inputDecoder

	// Act: focus-switching click on right pane must focus right, send focus-in, and swallow click+release.
	keys.feed([]byte("\x1b[<0;46;3M\x1b[<0;46;3m"), false, m.handleInput)

	// Assert
	if m.active != 1 {
		t.Fatalf("active pane is %d, want 1", m.active)
	}
	if got := right.queued.String(); got != "\x1b[I" {
		t.Fatalf("right pane received %q on focus switch, want only focus-in %q", got, "\x1b[I")
	}
	right.queued.Reset()

	// Act: clicking inside the already-focused right pane forwards pane-local coordinates (46 - 41 = 5).
	keys.feed([]byte("\x1b[<0;46;3M\x1b[<0;46;3m"), false, m.handleInput)

	// Assert
	if got, want := right.queued.String(), "\x1b[<0;5;3M\x1b[<0;5;3m"; got != want {
		t.Fatalf("right pane received %q, want %q", got, want)
	}
	right.queued.Reset()

	// Act: click left pane (switches focus back, sends blur to right), then wheel-scroll over right pane
	// and click/wheel inside left pane.
	keys.feed([]byte("\x1b[<0;10;2M\x1b[<0;10;2m"), false, m.handleInput)
	keys.feed([]byte("\x1b[<64;46;3M"), false, m.handleInput)
	keys.feed([]byte("\x1b[<0;10;2M\x1b[<0;10;2m\x1b[<65;10;2M"), false, m.handleInput)

	// Assert: left pane never receives raw mouse bytes; right pane got blur + pane-local wheel tick.
	if m.active != 0 {
		t.Fatalf("active pane is %d, want 0", m.active)
	}
	if got := left.queued.String(); got != "" {
		t.Fatalf("plain shell left pane received mouse bytes %q, want none", got)
	}
	if got, want := right.queued.String(), "\x1b[O\x1b[<64;5;3M"; got != want {
		t.Fatalf("right pane received %q, want %q", got, want)
	}
}

func TestLegacyX10ChildMouseForwardingPreservesRawBytesPastColumn95(t *testing.T) {
	// Arrange: wide pane with X10 mouse mode only (no SGR); column 101 (0-based 100) encodes as raw 0x85.
	p := &pane{screen: cvt.NewEmulator(120, 5), visible: true, offset: 0, mouseNormal: true}
	m := &mux{columns: 120, rows: 6, active: 0, panes: []*pane{p}}

	// Act
	m.handleMouse(mouseEvent{button: 0, x: 100, y: 2, release: false})
	m.handleMouse(mouseEvent{button: 0, x: 100, y: 2, release: true})

	// Assert: raw bytes must not be UTF-8 encoded (byte(100)+33 == 133 == 0x85).
	want := []byte{'\x1b', '[', 'M', 32, 133, 35, '\x1b', '[', 'M', 35, 133, 35}
	if got := p.queued.Bytes(); !bytes.Equal(got, want) {
		t.Fatalf("X10 bytes = %x, want %x", got, want)
	}
}

func TestRepeatedBorderCharactersKeepTheirGlyph(t *testing.T) {
	cases := []struct {
		name   string
		output []string
		want   string
	}{
		{
			name:   "a border after text does not turn into the last letter of that text",
			output: []string{"ok\r\n─\x1b[9b"},
			want:   "──────────",
		},
		{
			name:   "a repeat split across two reads",
			output: []string{"ok\r\n█\x1b[", "4b!"},
			want:   "█████!",
		},
		{
			name:   "a wide character",
			output: []string{"ok\r\n日\x1b[2b"},
			want:   "日日日",
		},
		{
			name:   "an ASCII character",
			output: []string{"ok\r\n-\x1b[4bab"},
			want:   "-----ab",
		},
		{
			name:   "a border inside a synchronized update",
			output: []string{"ok\r\n\x1b[?2026h─\x1b[9b"},
			want:   "──────────",
		},
		{
			name:   "a synchronized update that also hides the cursor",
			output: []string{"ok\r\n\x1b[?25;2026h─\x1b[9b\x1b[?2026l"},
			want:   "──────────",
		},
		{
			name:   "a repeat at the start of a row has nothing to repeat",
			output: []string{"\x1b[2;1H\x1b[3bok"},
			want:   "ok",
		},
		{
			name:   "a repeat past the screen stops after one screenful",
			output: []string{"ok\r\n─\x1b[2000000000b\x1b[H\x1b[2J\r\ndone"},
			want:   "done",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m := newMux(81, 6)
			m.shell = "/bin/sh"
			defer m.shutdown()
			if err := m.start(); err != nil {
				t.Fatal(err)
			}
			outer := cvt.NewEmulator(81, 6)
			defer outer.Close()

			// Act
			for _, output := range tc.output {
				m.handleOutput(paneEvent{pane: m.panes[0], output: []byte(output)})
			}
			if err := m.draw(outer); err != nil {
				t.Fatal(err)
			}

			// Assert
			left, _, _ := strings.Cut(strings.Split(outer.String(), "\n")[1], "│")
			if got := strings.TrimRight(left, " "); got != tc.want {
				t.Errorf("second row displays %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDragLeavingAMouseAppPaneStillEndsInThatApp(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 0, mouseButton: true, mouseSGR: true}
	right := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 41, mouseButton: true, mouseSGR: true}
	m := &mux{columns: 81, rows: 6, active: 1, panes: []*pane{left, right}}
	var keys inputDecoder

	// Act: press in the focused right pane, then move over the left pane and release on the controls row.
	keys.feed([]byte("\x1b[<0;46;3M\x1b[<32;10;3M\x1b[<0;10;6m"), false, m.handleInput)

	// Assert: the app sees the pointer stop at its nearest edge and the button come up.
	if got, want := right.queued.String(), "\x1b[<0;5;3M\x1b[<32;1;3M\x1b[<0;1;5m"; got != want {
		t.Errorf("app that owns the drag received %q, want %q", got, want)
	}
	if got := left.queued.String(); got != "" {
		t.Errorf("pane the pointer passed over received %q, want nothing", got)
	}
}

func TestDragStartingOnAnUnfocusedMouseAppReachesItWhole(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 41, mouseButton: true, mouseSGR: true}
	m := &mux{columns: 81, rows: 6, active: 0, panes: []*pane{left, right}}
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<0;46;3M\x1b[<32;49;3M\x1b[<0;49;3m"), false, m.handleInput)

	// Assert
	if got, want := right.queued.String(), "\x1b[<0;5;3M\x1b[<32;8;3M\x1b[<0;8;3m"; got != want {
		t.Errorf("app received %q, want the whole drag %q", got, want)
	}
}

func TestDragStartingOnTheDividerSendsNothingToAMouseApp(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(40, 5), visible: true, offset: 41, mouseButton: true, mouseSGR: true}
	m := &mux{columns: 81, rows: 6, active: 1, panes: []*pane{left, right}}
	var keys inputDecoder

	// Act: press on the divider (1-based column 41), then drag into the right pane.
	keys.feed([]byte("\x1b[<0;41;3M\x1b[<32;49;3M\x1b[<0;49;3m"), false, m.handleInput)

	// Assert
	if got := right.queued.String(); got != "" {
		t.Errorf("app received %q without a press, want nothing", got)
	}
	if m.selection != nil {
		t.Error("v selects text in the pane of a program that reads the mouse itself")
	}
}

func TestLastPaneKeepsTheMouseOnlyWhileItsAppAsksForIt(t *testing.T) {
	// Arrange
	m := newMux(81, 6)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	draw := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := m.draw(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	app := m.panes[0]
	m.handleOutput(paneEvent{pane: app, output: []byte("\x1b[?1002h\x1b[?1006h")})
	draw()

	// Act: close the other pane.
	m.handleInput(focusRight, nil)
	m.handleInput(closePane, nil)

	// Assert
	if frame := draw(); strings.Contains(frame, mouseExit) {
		t.Errorf("closing the other pane took the mouse away from the app: %q", frame)
	}

	// Act: the app stops asking for the mouse, as it does when it quits.
	m.handleOutput(paneEvent{pane: app, output: []byte("\x1b[?1002l\x1b[?1006l")})

	// Assert
	if frame := draw(); !strings.Contains(frame, mouseExit) {
		t.Errorf("shell prompt keeps mouse reporting on, so native selection stays blocked: %q", frame)
	}
}

func TestDragCopiesWhileOtherRowsKeepUpdating(t *testing.T) {
	// Arrange
	left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
	right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
	left.screen.WriteString("copy-target")
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	outer := cvt.NewEmulator(41, 4)
	defer outer.Close()
	var keys inputDecoder
	highlighted := func() bool {
		t.Helper()
		if err := m.draw(outer); err != nil {
			t.Fatal(err)
		}
		return outer.CellAt(0, 0).Style.Attrs&uv.AttrReverse != 0
	}

	// Act: a spinner on the last row redraws in the middle of the drag.
	keys.feed([]byte("\x1b[<0;1;1M"), false, m.handleInput)
	m.handleOutput(paneEvent{pane: left, output: []byte("\x1b[3;1Hworking.")})
	keys.feed([]byte("\x1b[<32;4;1M"), false, m.handleInput)
	m.handleOutput(paneEvent{pane: left, output: []byte("\x1b[3;1Hworking..")})
	keys.feed([]byte("\x1b[<0;4;1m"), false, m.handleInput)

	// Assert
	if copied != "copy" {
		t.Errorf("drag copied %q, want %q", copied, "copy")
	}

	// Act: the spinner redraws again after the copy.
	m.handleOutput(paneEvent{pane: left, output: []byte("\x1b[3;1Hworking...")})

	// Assert
	if !highlighted() {
		t.Error("highlight disappeared although the selected text did not change")
	}

	// Act: the selected text itself changes.
	m.handleOutput(paneEvent{pane: left, output: []byte("\x1b[1;1Hnew text")})

	// Assert
	if highlighted() {
		t.Error("highlight stayed on text that is no longer the copied text")
	}
}

func TestWheelScrollsFullScreenAppsThatDoNotReadTheMouse(t *testing.T) {
	cases := []struct {
		name  string
		modes string
		want  string
	}{
		{name: "full-screen app gets arrow keys", modes: "\x1b[?1049h", want: "\x1b[A\x1b[B"},
		{name: "full-screen app in application cursor mode", modes: "\x1b[?1049h\x1b[?1h", want: "\x1bOA\x1bOB"},
		{name: "mouse app gets the wheel report", modes: "\x1b[?1049h\x1b[?1000h\x1b[?1006h", want: "\x1b[<64;5;2M\x1b[<65;5;2M"},
		{name: "shell prompt gets nothing, so history does not move", modes: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			left := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 0}
			right := &pane{screen: cvt.NewEmulator(20, 3), visible: true, offset: 21}
			left.screen.SetCallbacks(cvt.Callbacks{
				EnableMode:  func(mode ansi.Mode) { left.noteMode(mode, true) },
				DisableMode: func(mode ansi.Mode) { left.noteMode(mode, false) },
			})
			left.screen.WriteString(tc.modes)
			m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}}
			var keys inputDecoder

			// Act: one tick up, one tick down over the left pane.
			keys.feed([]byte("\x1b[<64;5;2M\x1b[<65;5;2M"), false, m.handleInput)

			// Assert
			if got := left.queued.String(); got != tc.want {
				t.Errorf("app received %q, want %q", got, tc.want)
			}
		})
	}
}

// newProgramPane returns a pane without a shell, so a test can play the program: write output with
// pane.write or mux.handleOutput, and read what the program would receive from pane.queued.
func newProgramPane(t *testing.T, width, height, offset int) *pane {
	t.Helper()
	p := &pane{screen: cvt.NewEmulator(width, height), visible: true, offset: offset, repliesDone: make(chan struct{})}
	p.watchScreen()
	go p.readReplies()
	t.Cleanup(func() { p.screen.Close() })
	return p
}

// received ends the pane's replies and returns everything the program was sent.
func received(p *pane) string {
	p.screen.Close()
	<-p.repliesDone
	return p.queued.String()
}

func TestProgramsAreOnlyPromisedWhatVCanDeliver(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{name: "device attributes list the clipboard but no sixel images", query: "\x1b[c", want: "\x1b[?62;1;22;28;52c"},
		{name: "kitty keyboard query stays unanswered", query: "\x1b[?u", want: ""},
		{name: "modifyOtherKeys query stays unanswered", query: "\x1b[?4m", want: ""},
		{name: "kitty graphics query stays unanswered", query: "\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\", want: ""},
		{name: "sixel limits query stays unanswered", query: "\x1b[?2;1;0S", want: ""},
		{name: "24-bit color capability query stays unanswered", query: "\x1bP+q524742\x1b\\", want: ""},
		{name: "24-bit color style query stays unanswered", query: "\x1b[48;2;1;2;3m\x1bP$qm\x1b\\", want: ""},
		{name: "palette query stays unanswered", query: "\x1b]4;1;?\a", want: ""},
		{name: "synchronized output is not recognized", query: "\x1b[?2026$p", want: "\x1b[?2026;0$y"},
		{name: "pixel mouse is not recognized", query: "\x1b[?1016$p", want: "\x1b[?1016;0$y"},
		{name: "bracketed paste is available", query: "\x1b[?2004$p", want: "\x1b[?2004;2$y"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := newProgramPane(t, 40, 5, 0)

			// Act
			p.write([]byte(tc.query))

			// Assert
			if got := received(p); got != tc.want {
				t.Errorf("program received %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProgramAskingForPixelMouseStillGetsCellPositions(t *testing.T) {
	// Arrange
	app := newProgramPane(t, 40, 5, 0)
	m := &mux{columns: 40, rows: 5, active: 0, panes: []*pane{app}}
	app.write([]byte("\x1b[?1000h\x1b[?1006h\x1b[?1016h"))
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<0;5;3M"), false, m.handleInput)

	// Assert
	if got, want := received(app), "\x1b[<0;5;3M"; got != want {
		t.Errorf("program received %q, want %q", got, want)
	}
}

func TestTextWrappedByANarrowPaneComesBackWhenThePaneWidens(t *testing.T) {
	// Arrange: each of the three lines needs two rows once the pane is 20 columns wide.
	m := newMux(81, 5)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	left := m.panes[0]
	m.handleOutput(paneEvent{pane: left, output: []byte("\x1b[H\x1b[2Jfirst line of thirty columns..\r\nsecond line of thirty columns.\r\nthird line of thirty columns..\r\n$ ")})

	// Act: split the left pane, then close the new pane.
	m.handleInput(splitPane, nil)
	m.handleInput(closePane, nil)

	// Assert
	want := "first line of thirty columns..\nsecond line of thirty columns.\nthird line of thirty columns..\n$"
	if got := left.screen.String(); got != want {
		t.Errorf("pane displays %q after closing the split, want %q", got, want)
	}
}

func TestProgramsCanWriteTheClipboardButNotReadIt(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   string
	}{
		{name: "text a program copies", output: "\x1b]52;c;aGVsbG8=\a", want: "hello"},
		{name: "text without a named selection, as tmux sends it", output: "\x1b]52;;aGVsbG8=\x1b\\", want: "hello"},
		{name: "the last of several copies", output: "\x1b]52;c;b25l\a\x1b]52;c;dHdv\a", want: "two"},
		{name: "the X11 primary selection", output: "\x1b]52;p;aGVsbG8=\a", want: "user text"},
		{name: "a request to clear the clipboard", output: "\x1b]52;c;\a", want: "user text"},
		{name: "invalid base64", output: "\x1b]52;c;%%%\a", want: "user text"},
		{name: "a request to read the clipboard", output: "\x1b]52;c;?\a", want: "user text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the program runs in the pane that does not have the focus.
			left, app := newProgramPane(t, 20, 3, 0), newProgramPane(t, 20, 3, 21)
			clipboard := "user text"
			m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, app}, copyToClipboard: func(text string) { clipboard = text }}

			// Act
			m.handleOutput(paneEvent{pane: app, output: []byte(tc.output)})

			// Assert
			if clipboard != tc.want {
				t.Errorf("clipboard holds %q, want %q", clipboard, tc.want)
			}
			if got := received(app); got != "" {
				t.Errorf("program received %q, want no clipboard contents", got)
			}
		})
	}
}

func TestProgramCopyAlsoReachesHostsThatSupportOSC52(t *testing.T) {
	// Arrange
	app := newProgramPane(t, 20, 3, 0)
	m := &mux{columns: 20, rows: 3, active: 0, panes: []*pane{app}}
	var frame bytes.Buffer

	// Act
	m.handleOutput(paneEvent{pane: app, output: []byte("\x1b]52;c;aGVsbG8=\a")})
	if err := m.draw(&frame); err != nil {
		t.Fatal(err)
	}

	// Assert
	if want := "\x1b]52;c;aGVsbG8=\a"; !strings.Contains(frame.String(), want) {
		t.Errorf("frame %q does not pass on the copy %q", frame.String(), want)
	}
}

func TestBellInAnyPaneRingsTheHostTerminalOnce(t *testing.T) {
	// Arrange
	left, app := newProgramPane(t, 20, 3, 0), newProgramPane(t, 20, 3, 21)
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, app}}
	draw := func() string {
		t.Helper()
		var frame bytes.Buffer
		if err := m.draw(&frame); err != nil {
			t.Fatal(err)
		}
		return frame.String()
	}
	draw()

	// Act: the bell changes nothing on screen.
	m.handleOutput(paneEvent{pane: app, output: []byte("\a")})
	rung, next := draw(), draw()

	// Assert
	if got := strings.Count(rung, "\a"); got != 1 {
		t.Errorf("host received %d bells in %q, want 1", got, rung)
	}
	if next != "" {
		t.Errorf("next frame sends %q, want nothing", next)
	}

	// Act: a window title ends with the same byte but is no bell.
	m.handleOutput(paneEvent{pane: app, output: []byte("\x1b]0;title\a")})

	// Assert
	if frame := draw(); strings.Contains(frame, "\a") {
		t.Errorf("setting a title rang the bell: %q", frame)
	}
}

func TestFocusedProgramHearsWhenTheWindowLosesAndGainsFocus(t *testing.T) {
	// Arrange: both programs ask for focus reports; the left one has the focus.
	left, right := newProgramPane(t, 20, 3, 0), newProgramPane(t, 20, 3, 21)
	left.write([]byte("\x1b[?1004h"))
	right.write([]byte("\x1b[?1004h"))
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}}
	var keys inputDecoder

	// Act: some hosts report the current focus first; then the window loses and regains it.
	keys.feed([]byte("\x1b[I\x1b[O\x1b[I"), false, m.handleInput)

	// Assert
	if got, want := received(left), "\x1b[O\x1b[I"; got != want {
		t.Errorf("focused program received %q, want %q", got, want)
	}
	if got := received(right); got != "" {
		t.Errorf("unfocused program received %q, want nothing", got)
	}
	if !strings.Contains(terminalEnter, "\x1b[?1004h") {
		t.Errorf("terminalEnter %q does not ask the host for focus reports", terminalEnter)
	}
	if !strings.Contains(terminalExit, "\x1b[?1004l") {
		t.Errorf("terminalExit %q leaves focus reports on", terminalExit)
	}
}

func TestPaneSwitchInABackgroundWindowReportsFocusOnlyOnceTheWindowIsBack(t *testing.T) {
	// Arrange
	left, right := newProgramPane(t, 20, 3, 0), newProgramPane(t, 20, 3, 21)
	left.write([]byte("\x1b[?1004h"))
	right.write([]byte("\x1b[?1004h"))
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}}
	var keys inputDecoder

	// Act: the window loses the focus, v moves to the right pane, and the window comes back.
	keys.feed([]byte("\x1b[O"), false, m.handleInput)
	m.focus(1)
	whileInBackground := right.queued.String()
	keys.feed([]byte("\x1b[I"), false, m.handleInput)

	// Assert
	if whileInBackground != "" {
		t.Errorf("program received %q while the window was in the background, want nothing", whileInBackground)
	}
	if got, want := received(right), "\x1b[I"; got != want {
		t.Errorf("newly focused program received %q, want %q", got, want)
	}
	if got, want := received(left), "\x1b[O"; got != want {
		t.Errorf("program that had the focus received %q, want a single focus-out %q", got, want)
	}
}

func TestProgramsSeeTheHostTerminalColors(t *testing.T) {
	// Arrange: a light host answers both queries before the shells start.
	m := newMux(81, 5)
	m.shell = "/bin/sh"
	defer m.shutdown()
	var decoder inputDecoder
	input := make(chan []byte, 2)
	input <- []byte("\x1b]10;rgb:1111/2222/3333\a\x1b]11;rgb:ffff/")
	input <- []byte("ffff/eeee\x1b\\")

	// Act
	if _, open := m.awaitColors(input, &decoder, time.After(5*time.Second)); !open {
		t.Fatal("awaitColors reports a closed terminal")
	}
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	m.handleInput(splitPane, nil)

	// Assert: every pane reports the host's colors, including one opened later.
	for i, p := range m.panes {
		if got, want := color.RGBAModel.Convert(p.screen.ForegroundColor()), (color.RGBA{0x11, 0x22, 0x33, 0xff}); got != want {
			t.Errorf("pane %d reports text color %v, want %v", i, got, want)
		}
		if got, want := color.RGBAModel.Convert(p.screen.BackgroundColor()), (color.RGBA{0xff, 0xff, 0xee, 0xff}); got != want {
			t.Errorf("pane %d reports background color %v, want %v", i, got, want)
		}
	}
}

func TestKeysTypedWhileVStartsReachTheFirstShell(t *testing.T) {
	// Arrange
	m := &mux{columns: 20, rows: 3}
	input := make(chan []byte, 2)
	input <- []byte("ls\x1b]10;rgb:0000/0000/0000\a -l")
	input <- []byte("\r\x1b]11;rgb:ffff/ffff/ffff\a")

	// Act
	early, open := m.awaitColors(input, &inputDecoder{}, time.After(5*time.Second))
	shell := newProgramPane(t, 20, 3, 0)
	m.panes = []*pane{shell}
	for _, replay := range early {
		replay()
	}

	// Assert
	if !open {
		t.Error("awaitColors reports a closed terminal")
	}
	if got, want := received(shell), "ls -l\r"; got != want {
		t.Errorf("shell received %q, want %q", got, want)
	}
}

func TestLateColorReplyReachesProgramsAlreadyRunning(t *testing.T) {
	// Arrange: the host did not answer in time, so the pane answers with black.
	app := newProgramPane(t, 20, 3, 0)
	m := &mux{columns: 20, rows: 3, active: 0, panes: []*pane{app}}
	timeout := make(chan time.Time, 1)
	timeout <- time.Time{}
	if _, open := m.awaitColors(nil, &inputDecoder{}, timeout); !open {
		t.Fatal("awaitColors reports a closed terminal")
	}
	app.write([]byte("\x1b]11;?\a"))
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b]11;rgb:ffff/ffff/ffff\a"), false, m.handleInput)
	app.write([]byte("\x1b]11;?\a"))

	// Assert
	want := "\x1b]11;rgb:0000/0000/0000\a" + "\x1b]11;rgb:ffff/ffff/ffff\a"
	if got := received(app); got != want {
		t.Errorf("program received %q, want %q", got, want)
	}
}

func TestDragWithoutAButtonReleaseIsCopiedByTheNextInput(t *testing.T) {
	cases := []struct {
		name            string
		redraw          string
		next            string
		wantShell       string
		wantHighlighted bool
	}{
		{name: "a key", redraw: "\x1b[1;1Hdone", next: "x", wantShell: "x"},
		{name: "Ctrl+G", redraw: "\x1b[1;1Hdone", next: "\a"},
		{name: "a click", redraw: "\x1b[1;1Hdone", next: "\x1b[<0;10;2M\x1b[<0;10;2m"},
		{name: "a right click, with the text still there", redraw: "\x1b[3;1Hbusy", next: "\x1b[<2;10;2M", wantHighlighted: true},
		{name: "another app, with the text still there", redraw: "\x1b[3;1Hbusy", next: "\x1b[O", wantHighlighted: true},
		{name: "another app, with other text in its place", redraw: "\x1b[1;1Hdone", next: "\x1b[O"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: drag over "copy"; the release never comes and the program draws again.
			left, right := newProgramPane(t, 20, 3, 0), newProgramPane(t, 20, 3, 21)
			var copies []string
			m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copies = append(copies, text) }}
			m.handleOutput(paneEvent{pane: left, output: []byte("copy-target")})
			var keys inputDecoder
			keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;4;1M"), false, m.handleInput)
			m.handleOutput(paneEvent{pane: left, output: []byte(tc.redraw)})

			if err := m.draw(io.Discard); err != nil {
				t.Fatal(err)
			}
			m.dirty = false

			// Act
			keys.feed([]byte(tc.next), false, m.handleInput)

			// Assert
			if !m.dirty {
				t.Error("no frame is due, so a host that needs OSC 52 never gets the copy")
			}
			if !slices.Equal(copies, []string{"copy"}) {
				t.Errorf("copied %q, want one copy of the dragged text %q", copies, "copy")
			}
			if got := received(left); got != tc.wantShell {
				t.Errorf("shell received %q, want %q", got, tc.wantShell)
			}
			if highlighted := m.selection != nil; highlighted != tc.wantHighlighted {
				t.Errorf("highlight visible is %v, want %v", highlighted, tc.wantHighlighted)
			}
		})
	}
}

func TestClickWithoutAButtonReleaseCopiesNothing(t *testing.T) {
	// Arrange
	left, right := newProgramPane(t, 20, 3, 0), newProgramPane(t, 20, 3, 21)
	copied := ""
	m := &mux{columns: 41, rows: 4, active: 0, panes: []*pane{left, right}, copyToClipboard: func(text string) { copied = text }}
	m.handleOutput(paneEvent{pane: left, output: []byte("copy-target")})
	var keys inputDecoder

	// Act: press without moving, lose the release, then type.
	keys.feed([]byte("\x1b[<0;1;1Mx"), false, m.handleInput)

	// Assert
	if copied != "" {
		t.Errorf("click copied %q, want the clipboard unchanged", copied)
	}
}

func TestCopyAndBellSentRightBeforeTheLastShellExitsAreKept(t *testing.T) {
	// Arrange: a shell that prints, then copies "hello", rings the bell, and exits at once.
	shell := filepath.Join(t.TempDir(), "shell")
	script := "#!/bin/sh\nprintf output\nsleep 0.1\nprintf '\\033]52;c;aGVsbG8=\\a\\a'\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m := newMux(81, 5)
	m.shell = shell
	copied := 0
	m.copyToClipboard = func(string) { copied++ }
	// Nothing reads the first output until the shells are gone, so the copy is still on its way then.
	m.events = make(chan paneEvent)
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	for _, p := range m.panes {
		select {
		case <-p.exited:
		case <-time.After(300 * time.Millisecond): // macOS holds the exit until v reads the output
		}
	}

	// Act
	for len(m.panes) > 0 {
		m.handleOutput(<-m.events)
	}

	// Assert
	if copied != 2 {
		t.Errorf("%d of 2 shells copied their text", copied)
	}
	if got, want := m.hostSignals(), "\x1b]52;c;aGVsbG8=\a\a"; got != want {
		t.Errorf("host receives %q after the last shell exits, want %q", got, want)
	}
}

// twoPanes returns a mux with two shell panes of the given size and the list of what it copied.
func twoPanes(t *testing.T, width, height int) (m *mux, left, right *pane, copies *[]string) {
	t.Helper()
	left, right = newProgramPane(t, width, height, 0), newProgramPane(t, width, height, width+1)
	copies = &[]string{}
	m = &mux{
		columns: 2*width + 1, rows: height + 1, panes: []*pane{left, right},
		copyToClipboard: func(text string) { *copies = append(*copies, text) },
	}
	return m, left, right, copies
}

// screenOf draws the current frame into a fresh terminal and returns its rows.
func screenOf(t *testing.T, m *mux) []string {
	t.Helper()
	outer := cvt.NewEmulator(m.columns, m.rows)
	defer outer.Close()
	outer.Write([]byte(terminalEnter))
	m.previous, m.cursor = nil, ""
	if err := m.draw(outer); err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(outer.String(), "\n")
	for len(rows) < m.rows {
		rows = append(rows, "")
	}
	return rows
}

func TestDragStaysOnItsTextWhileThePaneScrolls(t *testing.T) {
	// Arrange: a full pane that keeps printing, like a build or Claude Code while it writes.
	m, left, _, copies := twoPanes(t, 20, 4)
	m.handleOutput(paneEvent{pane: left, output: []byte("row 1\r\nrow 2\r\nrow 3\r\nrow 4")})
	var keys inputDecoder

	// Act: press on row 2, let two rows scroll by, and release at the end of the row now third from the top.
	keys.feed([]byte("\x1b[<0;1;2M"), false, m.handleInput)
	m.handleOutput(paneEvent{pane: left, output: []byte("\r\nrow 5\r\nrow 6")})
	keys.feed([]byte("\x1b[<32;4;3M\x1b[<32;5;3M\x1b[<0;5;3m"), false, m.handleInput)

	// Assert: the copy starts at the row under the press, although it has left the screen.
	if want := []string{"row 2\nrow 3\nrow 4\nrow 5"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q, want %q", *copies, want)
	}
}

func TestDragStaysOnItsTextInAPaneWithALongHistory(t *testing.T) {
	// Arrange: more output than the pane keeps, so old lines are dropped all the time.
	m, left, _, copies := twoPanes(t, 20, 4)
	for range 40 {
		m.handleOutput(paneEvent{pane: left, output: []byte(strings.Repeat("old line\r\n", 500))})
	}
	m.handleOutput(paneEvent{pane: left, output: []byte("pressed here\r\n\r\n")})
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<0;1;2M"), false, m.handleInput)
	for range 20 {
		m.handleOutput(paneEvent{pane: left, output: []byte(strings.Repeat("x\r\n", 30))})
	}
	keys.feed([]byte("\x1b[<0;1;1m"), false, m.handleInput)

	// Assert
	if len(*copies) != 1 || !strings.HasPrefix((*copies)[0], "pressed here\n\nx\nx") {
		t.Errorf("copied %.60q, want text that starts at the pressed row", *copies)
	}
}

func TestDragOverAWrappedLineCopiesItWithoutExtraNewlines(t *testing.T) {
	// Arrange: the command takes two rows, and a space falls on the wrap.
	m, left, _, copies := twoPanes(t, 20, 5)
	m.handleOutput(paneEvent{pane: left, output: []byte("docker run --rm -it  -p 8080:80 nginx\r\nnext  \r\n")})
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;10;3M\x1b[<0;10;3m"), false, m.handleInput)

	// Assert
	if want := []string{"docker run --rm -it  -p 8080:80 nginx\nnext"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q, want %q", *copies, want)
	}
}

func TestDragToTheBottomOfAPaneCopiesNoEmptyRowsAfterTheText(t *testing.T) {
	// Arrange
	m, left, _, copies := twoPanes(t, 20, 10)
	m.handleOutput(paneEvent{pane: left, output: []byte("first\r\n\r\nsecond\r\n")})
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;20;10M\x1b[<0;20;10m"), false, m.handleInput)

	// Assert: the empty row between the two lines stays.
	if want := []string{"first\n\nsecond"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q, want %q", *copies, want)
	}
}

// Inside herdr a lost release costs two events: herdr then keeps the next press to itself.
func TestDragAfterALostButtonReleaseCopiesItsOwnText(t *testing.T) {
	cases := []struct {
		name string
		next string // what the host sends after the lost release
		want []string
	}{
		{name: "a drag in another place", next: "\x1b[<35;5;2M\x1b[<35;1;2M\x1b[<32;2;2M\x1b[<32;6;2M\x1b[<0;6;2m", want: []string{"first", "second"}},
		{name: "a key, then a drag", next: "a\x1b[<35;1;2M\x1b[<32;2;2M\x1b[<32;6;2M\x1b[<0;6;2m", want: []string{"first", "second"}},
		{name: "a click below the text", next: "\x1b[<35;3;4M\x1b[<0;3;4m", want: []string{"first"}},
		{name: "a drag whose press does arrive", next: "\x1b[<35;1;2M\x1b[<0;1;2M\x1b[<32;6;2M\x1b[<0;6;2m", want: []string{"first", "second"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a drag over "first" whose release never comes.
			m, left, _, copies := twoPanes(t, 20, 5)
			m.handleOutput(paneEvent{pane: left, output: []byte("first\r\nsecond\r\n")})
			var keys inputDecoder
			keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;5;1M"), false, m.handleInput)

			// Act
			keys.feed([]byte(tc.next), false, m.handleInput)

			// Assert
			if !slices.Equal(*copies, tc.want) {
				t.Errorf("copied %q, want %q", *copies, tc.want)
			}
		})
	}
}

func TestClickAfterALostButtonReleaseStillFocusesThePane(t *testing.T) {
	// Arrange
	m, _, _, _ := twoPanes(t, 20, 5)
	var keys inputDecoder
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;5;1M"), false, m.handleInput)

	// Act: the pointer moves to the right pane, and only the release of the click arrives.
	keys.feed([]byte("\x1b[<35;30;2M\x1b[<0;30;2m"), false, m.handleInput)

	// Assert
	if m.active != 1 {
		t.Errorf("pane %d has the focus, want the clicked pane 1", m.active)
	}
}

func TestReleaseThatHerdrMakesUpClicksNothing(t *testing.T) {
	// Arrange: a drag in the left pane loses its release, and the pointer ends up over the right pane.
	m, _, right, copies := twoPanes(t, 20, 5)
	right.write([]byte("\x1b[?1000h\x1b[?1006h"))
	var keys inputDecoder
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;5;1M\x1b[<35;30;3M"), false, m.handleInput)

	// Act: the window loses the focus, so herdr sends the release it still owed, from the end of the drag.
	keys.feed([]byte("\x1b[<0;25;1m\x1b[O"), false, m.handleInput)

	// Assert
	if m.active != 0 {
		t.Errorf("pane %d has the focus, want pane 0, where the person types", m.active)
	}
	if got := received(right); got != "" {
		t.Errorf("program received the click %q that nobody made", got)
	}
	if len(*copies) != 0 {
		t.Errorf("copied %q from empty rows, want nothing", *copies)
	}
}

func TestMouseAppHearsTheReleaseThatGotLost(t *testing.T) {
	// Arrange
	app := newProgramPane(t, 40, 5, 0)
	m := &mux{columns: 40, rows: 5, panes: []*pane{app}}
	app.write([]byte("\x1b[?1002h\x1b[?1006h"))
	var keys inputDecoder

	// Act: press, drag, lose the release, then move with no button down.
	keys.feed([]byte("\x1b[<0;5;3M\x1b[<32;9;3M\x1b[<35;20;1M"), false, m.handleInput)

	// Assert
	if got, want := received(app), "\x1b[<0;5;3M\x1b[<32;9;3M\x1b[<0;9;3m"; got != want {
		t.Errorf("program received %q, want %q", got, want)
	}
}

func TestStrayReleaseWithoutALostDragClicksNothing(t *testing.T) {
	// Arrange
	app := newProgramPane(t, 40, 5, 0)
	m := &mux{columns: 40, rows: 5, panes: []*pane{app}}
	app.write([]byte("\x1b[?1000h\x1b[?1006h"))
	var keys inputDecoder

	// Act: a button that went down in another window comes up here.
	keys.feed([]byte("\x1b[<35;5;3M\x1b[<0;5;3m"), false, m.handleInput)

	// Assert
	if got := received(app); got != "" {
		t.Errorf("program received %q, want nothing", got)
	}
}

func TestHighlightIsCopiedOnceThePointerRests(t *testing.T) {
	// Arrange: a drag whose release never comes, and no further input.
	m, left, _, copies := twoPanes(t, 20, 5)
	m.handleOutput(paneEvent{pane: left, output: []byte("copy-target and more")})
	var keys inputDecoder
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;4;1M"), false, m.handleInput)

	// Act
	m.copyRestingDrag()

	// Assert
	if want := []string{"copy"}; !slices.Equal(*copies, want) {
		t.Fatalf("copied %q, want %q", *copies, want)
	}

	// Act: the button was still down, the drag goes on, and the release arrives.
	keys.feed([]byte("\x1b[<32;11;1M"), false, m.handleInput)
	m.copyRestingDrag()
	keys.feed([]byte("\x1b[<0;11;1m"), false, m.handleInput)

	// Assert: the whole drag is copied, and only once.
	if want := []string{"copy", "copy-target"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q, want %q", *copies, want)
	}
}

func TestDragIsCopiedAgainWhenAProgramCopiedInBetween(t *testing.T) {
	// Arrange: the pointer rests in a drag, so its text is on the clipboard already.
	m, left, right, copies := twoPanes(t, 20, 5)
	m.handleOutput(paneEvent{pane: left, output: []byte("dragged text")})
	var keys inputDecoder
	keys.feed([]byte("\x1b[<0;1;1M\x1b[<32;7;1M"), false, m.handleInput)
	m.copyRestingDrag()

	// Act: a program in the other pane copies "program" with OSC 52, then the button comes up.
	m.handleOutput(paneEvent{pane: right, output: []byte("\x1b]52;c;cHJvZ3JhbQ==\a")})
	keys.feed([]byte("\x1b[<0;7;1m"), false, m.handleInput)

	// Assert
	if want := []string{"dragged", "program", "dragged"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q, want %q", *copies, want)
	}
}

func TestDragGoesOnWhenAnotherPaneClosesDuringIt(t *testing.T) {
	cases := []struct {
		name      string
		output    string
		want      string
		wantEnded bool // whether the closing pane ends the drag
	}{
		{name: "text that stays in place", output: "\x1b[H\x1b[2JDRAGME and the rest", want: "DRAGME and"},
		// 45 letters take two rows in the narrow pane and one in the wide one.
		{name: "text that moves copies what the drag held", output: "\x1b[H\x1b[2J" + strings.Repeat("w", 45) + "\r\nDRAGME", want: "DRAGME", wantEnded: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m := newMux(81, 6)
			m.shell = "/bin/sh"
			defer m.shutdown()
			if err := m.start(); err != nil {
				t.Fatal(err)
			}
			var copies []string
			m.copyToClipboard = func(text string) { copies = append(copies, text) }
			left, right := m.panes[0], m.panes[1]
			m.handleOutput(paneEvent{pane: left, output: []byte(tc.output)})
			var keys inputDecoder
			row := strings.Count(tc.output, "\n")*2 + 1
			keys.feed([]byte(fmt.Sprintf("\x1b[<0;1;%dM\x1b[<32;6;%dM", row, row)), false, m.handleInput)

			var frame bytes.Buffer
			draw := func() string {
				t.Helper()
				frame.Reset()
				if err := m.draw(&frame); err != nil {
					t.Fatal(err)
				}
				return frame.String()
			}
			draw()

			// Act: the other shell exits, then the button comes up further right.
			m.handleOutput(paneEvent{pane: right, exited: true})
			closed := draw()
			keys.feed([]byte(fmt.Sprintf("\x1b[<32;10;%dM\x1b[<0;10;%dm", row, row)), false, m.handleInput)

			// Assert
			if want := []string{tc.want}; !slices.Equal(copies, want) {
				t.Errorf("copied %q, want %q", copies, want)
			}
			if stopped := strings.Contains(closed, mouseExit); stopped != tc.wantEnded {
				t.Errorf("mouse reports stop with the closing pane: %v, want %v", stopped, tc.wantEnded)
			}
			if after := closed + draw(); !strings.Contains(after, mouseExit) {
				t.Error("the last shell keeps mouse reporting on after the drag, so native selection stays blocked")
			}
		})
	}
}

func TestDragThatStartsOnTheDividerSelectsFromTheEdgeOfThePaneItEnters(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "into the right pane", input: "\x1b[<0;21;1M\x1b[<32;22;1M\x1b[<32;31;1M\x1b[<0;31;1m", want: "right text"},
		{name: "into the right pane, fast", input: "\x1b[<0;21;1M\x1b[<32;31;1M\x1b[<0;31;1m", want: "right text"},
		{name: "into the left pane", input: "\x1b[<0;21;1M\x1b[<32;17;1M\x1b[<0;17;1m", want: "edge"},
		{name: "up from the controls row", input: "\x1b[<0;25;6M\x1b[<32;22;1M\x1b[<0;22;1m", want: "right text"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m, left, right, copies := twoPanes(t, 20, 5)
			m.handleOutput(paneEvent{pane: left, output: []byte("text up to its  edge")})
			m.handleOutput(paneEvent{pane: right, output: []byte("right text")})
			var keys inputDecoder

			// Act
			keys.feed([]byte(tc.input), false, m.handleInput)

			// Assert
			if want := []string{tc.want}; !slices.Equal(*copies, want) {
				t.Errorf("copied %q, want %q", *copies, want)
			}
		})
	}
}

func TestPointerMovementReachesTheProgramUnderItWhenItAsksForIt(t *testing.T) {
	// Arrange: only the right program asks for all motion, as Warp and Emacs do for their menus.
	m, left, right, _ := twoPanes(t, 20, 5)
	left.write([]byte("\x1b[?1002h\x1b[?1006h"))
	right.write([]byte("\x1b[?1003h\x1b[?1006h"))
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<35;5;2M\x1b[<35;25;3M"), false, m.handleInput)

	// Assert
	if !strings.Contains(mouseEnter, "\x1b[?1003h") {
		t.Errorf("v asks the host for %q, which leaves out movement with no button down", mouseEnter)
	}
	if got, want := received(right), "\x1b[<35;4;3M"; got != want {
		t.Errorf("program under the pointer received %q, want %q", got, want)
	}
	if got := received(left); got != "" {
		t.Errorf("program that asked only for drags received %q, want nothing", got)
	}
}

func TestLatePressReachesTheProgramBeforeTheMotion(t *testing.T) {
	// Arrange: a datagram socket in place of the PTY, where each read returns exactly one write.
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	program, terminal := os.NewFile(uintptr(fds[0]), "program"), os.NewFile(uintptr(fds[1]), "terminal")
	defer program.Close()
	defer terminal.Close()
	// A write that never comes must fail the test, not hang it.
	if err := unix.SetsockoptTimeval(fds[0], unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 5}); err != nil {
		t.Fatal(err)
	}
	m, _, right, _ := twoPanes(t, 20, 5)
	right.write([]byte("\x1b[?1002h\x1b[?1006h"))
	right.master, right.stopped, right.wakeWriter = terminal, make(chan struct{}), make(chan struct{}, 1)
	defer close(right.stopped)
	var keys inputDecoder
	keys.feed([]byte("\x1b[<0;25;3M\x1b[<32;28;3M\x1b[<0;28;3m"), false, m.handleInput)
	read := func() string {
		t.Helper()
		buf := make([]byte, 256)
		n, err := unix.Read(fds[0], buf)
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n])
	}

	// Act
	start := time.Now()
	go right.writeInput()
	first, second := read(), read()
	took := time.Since(start)

	// Assert
	if want := "\x1b[<0;4;3M"; first != want {
		t.Errorf("first write holds %q, want only the press %q", first, want)
	}
	if want := "\x1b[<32;7;3M\x1b[<0;7;3m"; second != want {
		t.Errorf("second write holds %q, want %q", second, want)
	}
	if took < latePressPause {
		t.Errorf("the motion followed after %v, want at least %v", took, latePressPause)
	}
}

func TestWheelShowsShellOutputThatScrolledOff(t *testing.T) {
	// Arrange
	m, left, _, copies := twoPanes(t, 20, 4)
	m.handleOutput(paneEvent{pane: left, output: []byte("one\r\ntwo\r\nthree\r\nfour\r\nfive\r\nsix\r\nseven")})
	var keys inputDecoder

	// Act
	keys.feed([]byte("\x1b[<64;5;2M"), false, m.handleInput)

	// Assert
	rows := screenOf(t, m)
	if got, want := strings.Fields(rows[0])[0], "one"; got != want {
		t.Errorf("first row starts with %q after one wheel tick up, want %q", got, want)
	}
	if !strings.Contains(rows[0], "[3/3]│") {
		t.Errorf("first row is %q, want the position [3/3] at the pane's right edge", rows[0])
	}

	// Act: new output arrives, and a drag copies from the old rows.
	m.handleOutput(paneEvent{pane: left, output: []byte("\r\neight")})
	keys.feed([]byte("\x1b[<0;1;2M\x1b[<32;5;3M\x1b[<0;5;3m"), false, m.handleInput)

	// Assert: the view and the copy stay on the rows the person reads.
	if want := []string{"two\nthree"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q from the history, want %q", *copies, want)
	}

	// Act: typing goes back to the prompt.
	keys.feed([]byte("l"), false, m.handleInput)

	// Assert
	if got := screenOf(t, m); !strings.HasPrefix(got[3], "eight") || strings.Contains(got[0], "[") {
		t.Errorf("screen after typing is %q, want the latest output and no position", got)
	}
}

func TestCtrlGUpAndDownPageThroughTheHistoryOfTheLastPane(t *testing.T) {
	// Arrange: with one pane left the wheel belongs to the terminal.
	shell := newProgramPane(t, 20, 4, 0)
	m := &mux{columns: 20, rows: 4, panes: []*pane{shell}}
	m.handleOutput(paneEvent{pane: shell, output: []byte("1\r\n2\r\n3\r\n4\r\n5\r\n6\r\n7\r\n8\r\n9")})
	var keys inputDecoder

	// Act & Assert
	keys.feed([]byte("\a\x1b[A"), false, m.handleInput)
	if got := screenOf(t, m)[1]; got != "4" {
		t.Errorf("second row is %q after Ctrl+G Up, want %q", got, "4")
	}
	keys.feed([]byte("\a\x1bOB"), false, m.handleInput)
	if got := screenOf(t, m)[3]; got != "9" {
		t.Errorf("last row is %q after Ctrl+G Down, want %q", got, "9")
	}
}

func TestCharactersSplitAcrossReadsStayWhole(t *testing.T) {
	cases := []struct {
		name   string
		output []string
		want   string
	}{
		{name: "combining dakuten in the next read", output: []string{"か", "\u3099!"}, want: "か\u3099!"},
		{name: "one character cut in the middle", output: []string{"a\xe6\x97", "\xa5b"}, want: "a日b"},
		{name: "mark cut in the middle", output: []string{"か\xe3\x82", "\x99!"}, want: "か\u3099!"},
		{name: "emoji family one part at a time", output: []string{"👨", "\u200d", "👩", "\u200d👧", "!"}, want: "👨\u200d👩\u200d👧!"},
		{name: "flag in two reads", output: []string{"🇯", "🇵🇯🇵"}, want: "🇯🇵🇯🇵"},
		{name: "accent after a letter in the last column", output: []string{"123456789e", "\u0301"}, want: "123456789e\u0301"},
		{name: "accent after a color change", output: []string{"123456789e", "\x1b[31m", "\u0301"}, want: "123456789e\u0301"},
		{name: "mark after a wide character in the last columns", output: []string{"12345678か", "\u3099"}, want: "12345678か\u3099"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := newProgramPane(t, 10, 2, 0)

			// Act
			for _, output := range tc.output {
				p.write([]byte(output))
			}

			// Assert
			if got := strings.TrimRight(p.screen.String(), "\n"); got != tc.want {
				t.Errorf("pane shows %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWindowTitleSplitBeforeAMarkStaysWhole(t *testing.T) {
	for _, before := range []string{"", "か"} {
		t.Run("title starts with "+before, func(t *testing.T) {
			// Arrange: the screen ends with the same character as the first part of the title.
			p := newProgramPane(t, 20, 2, 0)

			// Act: the title goes on in the next read, which starts with a combining dakuten.
			p.write([]byte("か\x1b]0;" + before))
			p.write([]byte("\u3099 build\a"))

			// Assert
			if want := before + "\u3099 build"; p.title != want {
				t.Errorf("title is %q, want %q", p.title, want)
			}
			if got := strings.TrimRight(p.screen.String(), " \n"); got != "か" {
				t.Errorf("pane shows %q, want no part of the title", got)
			}
		})
	}
}

func TestHalfWidthKanaWithAMarkTakesTwoCells(t *testing.T) {
	// Arrange
	m, left, _, copies := twoPanes(t, 40, 3)
	var keys inputDecoder

	// Act: drag over the last word, where a terminal shows it.
	m.handleOutput(paneEvent{pane: left, output: []byte("| ｻｰﾊﾞｰ ﾊﾟ | STATUS=OK |")})
	keys.feed([]byte("\x1b[<0;14;1M\x1b[<32;22;1M\x1b[<0;22;1m"), false, m.handleInput)

	// Assert
	if want := []string{"STATUS=OK"}; !slices.Equal(*copies, want) {
		t.Errorf("copied %q, want %q", *copies, want)
	}
	if got := left.screen.CursorPosition().X; got != 24 {
		t.Errorf("cursor is in column %d, want 24", got)
	}
}

func TestClearedTextStaysAwayAfterThePaneGetsShorterAndTaller(t *testing.T) {
	for _, clearing := range []string{"\x1b[H\x1b[2J", "\x1b[3J\x1b[H\x1b[2J", "\x1b[H\x1b[J", "\x1b[H\x1b[2;J"} {
		t.Run(strings.ReplaceAll(clearing, "\x1b", "ESC "), func(t *testing.T) {
			// Arrange
			p := newProgramPane(t, 20, 8, 0)
			p.write([]byte("OLD 1\r\nOLD 2\r\nOLD 3 is long enough to wrap\r\nOLD 4\r\n"))
			p.write([]byte(clearing))
			p.write([]byte("new 1\r\nnew 2\r\nnew 3\r\nnew 4\r\nnew 5\r\nnew 6\r\nnew 7\r\nnew 8"))

			// Act
			p.screen.Resize(20, 3)
			p.screen.Resize(20, 12)

			// Assert
			want := "new 1\nnew 2\nnew 3\nnew 4\nnew 5\nnew 6\nnew 7\nnew 8"
			if got := strings.TrimRight(p.screen.String(), "\n"); got != want {
				t.Errorf("pane shows %q, want %q", got, want)
			}
		})
	}
}

func TestClearingInTheMiddleOfAWrappedLineDoesNotJoinItToNewOutput(t *testing.T) {
	// Arrange: the first half of a long line is above the screen, the second half on it.
	p := newProgramPane(t, 10, 3, 0)
	p.write([]byte("top\r\nabcdefghijKLMNO\r\nx\r\ny"))

	// Act
	p.write([]byte("\x1b[H\x1b[2Jnew"))
	p.screen.Resize(30, 3)

	// Assert
	if got := strings.TrimRight(p.screen.String(), "\n"); got != "new" {
		t.Errorf("pane shows %q, want only the new output", got)
	}
}

func TestOutputStaysWhenAPromptThatWrappedGetsRoomAgain(t *testing.T) {
	// Arrange: a prompt of 16 cells wraps once the pane is 10 columns wide.
	p := newProgramPane(t, 30, 6, 0)
	p.write([]byte("result 3: FAILED\r\nuser@mac (main) >"))

	// Act: what zsh does on a size change: go to the start of its row, erase, and print the prompt again.
	p.screen.Resize(12, 6)
	p.write([]byte("\r\x1b[Juser@mac (main) >"))
	p.screen.Resize(40, 6)
	p.write([]byte("\r\x1b[A\x1b[Juser@mac (main) >"))

	// Assert
	if got := p.screen.String(); !strings.Contains(got, "result 3: FAILED") {
		t.Errorf("pane shows %q, want the last line of output kept", got)
	}
}

func TestFocusedPaneSetsTheWindowTitleAndCursorShape(t *testing.T) {
	// Arrange
	m, left, right, _ := twoPanes(t, 20, 4)
	frame := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := m.draw(&out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	m.handleOutput(paneEvent{pane: right, output: []byte("\x1b]2;right title\a\x1b[4 q")})
	if first := frame(); strings.Contains(first, "right title") || strings.Contains(first, " q") {
		t.Errorf("frame %q shows the state of a pane without the focus", first)
	}

	// Act: Neovim in the focused pane enters Insert mode.
	m.handleOutput(paneEvent{pane: left, output: []byte("\x1b]0;left\x07\x1b[6 q")})

	// Assert
	if got := frame(); !strings.Contains(got, titleSave+"\x1b]0;left\a") || !strings.Contains(got, "\x1b[6 q") {
		t.Errorf("frame %q lacks the title or the bar cursor of the focused pane", got)
	}
	m.handleOutput(paneEvent{pane: left, output: []byte("more")})
	if got := frame(); strings.Contains(got, "\x1b]0;") || strings.Contains(got, " q") {
		t.Errorf("frame %q repeats a title or cursor shape that did not change", got)
	}

	// Act: click the other pane.
	var keys inputDecoder
	keys.feed([]byte("\x1b[<0;30;2M\x1b[<0;30;2m"), false, m.handleInput)

	// Assert
	if got := frame(); !strings.Contains(got, "\x1b]0;right title\a") || !strings.Contains(got, "\x1b[4 q") {
		t.Errorf("frame %q lacks the title or the underline cursor of the newly focused pane", got)
	}
}

func TestHostColorsAreAskedForAgain(t *testing.T) {
	cases := []struct {
		name string
		act  func(m *mux, p *pane)
	}{
		{name: "when the window gets the focus back", act: func(m *mux, _ *pane) {
			m.handleInput(windowBlurred, nil)
			m.handleInput(windowFocused, nil)
		}},
		{name: "when Enter may start a program", act: func(m *mux, _ *pane) {
			m.handleInput(shellInput, []byte("nvim\r"))
		}},
		{name: "when a program asks for the background", act: func(m *mux, p *pane) {
			m.handleOutput(paneEvent{pane: p, output: []byte("\x1b]11;?\a")})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m, left, _, _ := twoPanes(t, 20, 4)
			var out bytes.Buffer
			if err := m.draw(&out); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), colorQuery) {
				t.Fatal("a plain frame asks for the colors")
			}
			out.Reset()

			// Act
			tc.act(m, left)
			if err := m.draw(&out); err != nil {
				t.Fatal(err)
			}

			// Assert
			if got := strings.Count(out.String(), colorQuery); got != 1 {
				t.Errorf("frame asks for the colors %d times, want 1", got)
			}
		})
	}
}

func TestLateColorRepliesAreReadBeforeVEnds(t *testing.T) {
	// Arrange: v asked for both colors, and one reply is still on its way.
	m := &mux{colorsDue: 2, background: color.White}
	input := make(chan []byte, 2)
	input <- []byte("\x1b]10;rgb:0000/0000/0000\a")
	input <- []byte("\x1b]11;rgb:ffff/ffff/ffff\a")

	// Act
	m.lateColors(input, &inputDecoder{}, time.After(5*time.Second))

	// Assert
	if m.colorsDue != 0 || len(input) != 0 {
		t.Errorf("%d replies are still due and %d unread, want none", m.colorsDue, len(input))
	}
}

func TestFrameNeverShowsAClearedRow(t *testing.T) {
	// Arrange
	m, left, _, _ := twoPanes(t, 20, 4)
	var out bytes.Buffer
	if err := m.draw(&out); err != nil {
		t.Fatal(err)
	}
	out.Reset()

	// Act
	m.handleOutput(paneEvent{pane: left, output: []byte("load ███░░ 42% ─┤")})
	if err := m.draw(&out); err != nil {
		t.Fatal(err)
	}

	// Assert
	frame := out.String()
	if !strings.HasPrefix(frame, "\x1b[?2026h") || !strings.HasSuffix(frame, "\x1b[?2026l") {
		t.Errorf("frame %q is not one synchronized update", frame)
	}
	if strings.Contains(frame, "\x1b[2K") {
		t.Errorf("frame %q clears a row before it draws it", frame)
	}
}

func TestNewPaneAndVItselfFollowTheShellsDirectory(t *testing.T) {
	// Arrange: a shell that does not report its directory, like zsh in v.
	start, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(start)
	target, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := newMux(81, 6)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}

	// Act
	m.panes[0].send([]byte("cd '" + target + "'\n"))
	deadline := time.Now().Add(5 * time.Second)
	for m.panes[0].workingDirectory() != target && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	m.followDirectory()
	m.handleInput(splitPane, nil)

	// Assert
	if got, _ := os.Getwd(); got != target {
		t.Errorf("v runs in %q, want the focused shell's directory %q", got, target)
	}
	if got := m.panes[1].directory; got != target {
		t.Errorf("new pane starts in %q, want %q", got, target)
	}
}

func TestSplitWorksInADeletedDirectory(t *testing.T) {
	// Arrange
	m := newMux(81, 6)
	m.shell = "/bin/sh"
	defer m.shutdown()
	if err := m.start(); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()

	// Act
	p, err := m.openShell(filepath.Join(parent, "gone", "deeper"), 20)

	// Assert
	if err != nil {
		t.Fatalf("no pane opened: %v", err)
	}
	defer p.close()
	if p.directory != parent {
		t.Errorf("shell starts in %q, want the closest directory that exists, %q", p.directory, parent)
	}
}

func TestEveryColorQuestionIsAnsweredBeforeVEnds(t *testing.T) {
	// Arrange: the window got the focus twice before the host answered.
	m, _, _, _ := twoPanes(t, 20, 4)
	m.background = color.White
	for range 2 {
		m.handleInput(windowBlurred, nil)
		m.handleInput(windowFocused, nil)
		if err := m.draw(io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	input := make(chan []byte, 1)
	input <- []byte(strings.Repeat("\x1b]10;rgb:0000/0000/0000\a\x1b]11;rgb:ffff/ffff/ffff\a", 2))

	// Act & Assert: four replies belong to v.
	if m.colorsDue != 4 {
		t.Errorf("%d replies are due, want 4", m.colorsDue)
	}
	m.lateColors(input, &inputDecoder{}, time.After(5*time.Second))
	if m.colorsDue != 0 {
		t.Errorf("%d replies are left for the shell, want none", m.colorsDue)
	}
}

func TestEscapeLeavesTheHistoryWithoutReachingTheProgram(t *testing.T) {
	// Arrange: Claude Code writes into the normal screen, and the person has scrolled up.
	m, left, _, _ := twoPanes(t, 20, 3)
	m.handleOutput(paneEvent{pane: left, output: []byte("1\r\n2\r\n3\r\n4\r\n5\r\n6")})
	var keys inputDecoder
	keys.feed([]byte("\x1b[<64;5;2M"), false, m.handleInput)

	// Act: Esc twice. A lone Escape byte counts as Esc after a timeout.
	for range 2 {
		keys.feed([]byte("\x1b"), false, m.handleInput)
		keys.feed(nil, true, m.handleInput)
	}

	// Assert: the first Esc only went back, the second one is for the program.
	if got := screenOf(t, m)[2]; !strings.HasPrefix(got, "6") {
		t.Errorf("last row is %q, want the latest output", got)
	}
	if got, want := received(left), "\x1b"; got != want {
		t.Errorf("program received %q, want one Esc %q", got, want)
	}
}

func TestControlsAreReadableOnLightAndDarkBackgrounds(t *testing.T) {
	// Arrange
	m, _, _, _ := twoPanes(t, 40, 3)
	outer := cvt.NewEmulator(81, 4)
	defer outer.Close()
	bottomRow := func() string {
		t.Helper()
		m.previous = nil
		if err := m.draw(outer); err != nil {
			t.Fatal(err)
		}
		return strings.Split(outer.String(), "\n")[3]
	}

	// Act: show the keys, then a message.
	m.awaiting = true
	keys := bottomRow()
	arrow := outer.CellAt(1, 3).Style
	m.awaiting, m.message = false, "No room to split"
	message := bottomRow()

	// Assert: no fixed color, which would vanish on one of the two.
	if !strings.HasPrefix(keys, " ←/→ focus") || arrow.Fg != nil || arrow.Attrs&uv.AttrBold == 0 {
		t.Errorf("key in %q has the color %v, want the terminal's own text color in bold", keys, arrow.Fg)
	}
	if fg := outer.CellAt(1, 3).Style.Fg; !strings.HasPrefix(message, " No room") || fg != nil {
		t.Errorf("message %q has the color %v, want the terminal's own text color", message, fg)
	}
}

// paneRows returns what a pane shows, from its history or its live screen, without padding.
func paneRows(p *pane) []string {
	rows := strings.Split(ansi.Strip(renderPane(p, nil)), "\n")
	for i, row := range rows {
		rows[i] = strings.TrimRight(row, " ")
	}
	return rows
}

func TestHistoryViewStaysOnItsRowWhenThePaneChangesSize(t *testing.T) {
	cases := []struct {
		name          string
		line          string // printed 40 times after its number
		width, height int
	}{
		{name: "taller", line: "short", width: 20, height: 9},
		{name: "shorter", line: "short", width: 20, height: 3},
		{name: "wider, so that wrapped lines join", line: "a line that wraps in twenty cells", width: 60, height: 6},
		{name: "narrower, so that lines wrap", line: "a line that wraps", width: 11, height: 6},
		{name: "wider, with rows that a wide character did not fit", line: "a日本語日本語日本語日本語日本語", width: 60, height: 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the view starts at line 20.
			p := newProgramPane(t, 20, 6, 0)
			for i := range 40 {
				p.write([]byte(fmt.Sprintf("%02d %s\r\n", i, tc.line)))
			}
			for !strings.HasPrefix(paneRows(p)[0], "20 ") {
				if !p.scrollBy(1) {
					t.Fatal("line 20 is not in the history")
				}
			}

			// Act
			p.resizeScreen(tc.width, tc.height)

			// Assert
			if got := paneRows(p)[0]; !strings.HasPrefix(got, "20 ") {
				t.Errorf("first row is %q, want line 20", got)
			}

			// Act
			p.resizeScreen(20, 6)

			// Assert
			if got := paneRows(p)[0]; !strings.HasPrefix(got, "20 ") {
				t.Errorf("first row is %q after going back, want line 20", got)
			}
		})
	}
}

func TestHistoryViewStaysInTheMiddleOfAWrappedLine(t *testing.T) {
	for _, size := range [][2]int{{21, 9}, {21, 3}, {60, 6}, {11, 6}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			// Arrange: one line of 260 different wide characters. Each row holds ten and leaves a cell empty.
			p := newProgramPane(t, 21, 6, 0)
			line := []rune{}
			for i := range 260 {
				line = append(line, rune(0x4e00+i))
			}
			p.write([]byte(string(line) + "\r\n" + strings.Repeat("later output\r\n", 40)))
			for !strings.HasPrefix(paneRows(p)[0], string(line[200])) {
				if !p.scrollBy(1) {
					t.Fatal("the character is not in the history")
				}
			}

			// Act
			p.resizeScreen(size[0], size[1])

			// Assert
			if got := paneRows(p)[0]; !strings.ContainsRune(got, line[200]) {
				t.Errorf("first row is %q, want the row with %q", got, line[200])
			}
		})
	}
}

func TestTextAboveAClearedScreenStaysAwayWhenThePaneGrows(t *testing.T) {
	cases := []struct {
		name  string
		old   string // printed 40 times before the clear
		sizes [][2]int
	}{
		{name: "shorter, then taller", old: "OLD", sizes: [][2]int{{30, 4}, {30, 12}}},
		{name: "much taller", old: "OLD", sizes: [][2]int{{30, 30}}},
		{name: "narrow, then wide", old: "OLD", sizes: [][2]int{{8, 12}, {60, 12}}},
		{name: "narrow and shorter, then wide and taller", old: "OLD", sizes: [][2]int{{8, 4}, {60, 24}}},
		{name: "wider, with old lines that wrapped", old: "OLD text that takes two rows in thirty cells", sizes: [][2]int{{60, 24}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: old lines scrolled off, then Ctrl+L, then enough output to fill the pane.
			p := newProgramPane(t, 30, 12, 0)
			for i := range 40 {
				p.write([]byte(fmt.Sprintf("%d %s\r\n", i, tc.old)))
			}
			output := "\x1b[H\x1b[2J"
			want := []string{}
			for i := range 11 {
				line := fmt.Sprintf("new line %d", i)
				output, want = output+line+"\r\n", append(want, line)
			}
			p.write([]byte(output + "$ "))

			// Act
			for _, size := range tc.sizes {
				p.resizeScreen(size[0], size[1])
			}
			p.write([]byte("typed"))

			// Assert: the new output is whole, nothing old is above it, and typing goes to the prompt.
			got := paneRows(p)
			for len(got) > 0 && got[len(got)-1] == "" {
				got = got[:len(got)-1]
			}
			if want = append(want, "$ typed"); !slices.Equal(got, want) {
				t.Errorf("pane shows %q, want %q", got, want)
			}
		})
	}
}

func TestOutputComesBackAfterAShellDrewItsPromptInAShortPane(t *testing.T) {
	// Arrange: the pane has room only for a prompt of two lines.
	p := newProgramPane(t, 30, 6, 0)
	p.write([]byte("1\r\n2\r\n3\r\n4\r\n~/project\r\n$ "))
	p.resizeScreen(30, 2)

	// Act: zsh goes to the first line of its prompt, erases from there, and prints it again.
	p.write([]byte("\r\x1b[A\x1b[J~/project\r\n$ "))
	p.resizeScreen(30, 6)

	// Assert
	if got, want := paneRows(p), []string{"1", "2", "3", "4", "~/project", "$"}; !slices.Equal(got, want) {
		t.Errorf("pane shows %q, want %q", got, want)
	}
}

func TestResizeInTheMiddleOfASequenceDoesNotBreakIt(t *testing.T) {
	for _, tc := range []struct{ name, first, second, title string }{
		{name: "color", first: "\x1b[3", second: "1mred"},
		{name: "window title", first: "\x1b]0;half", second: " title\ared", title: "half title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: growing this pane brings old lines back, which v has to scroll off again.
			p := newProgramPane(t, 30, 6, 0)
			p.write([]byte(strings.Repeat("OLD\r\n", 20) + "\x1b[H\x1b[2J1\r\n2\r\n3\r\n4\r\n5\r\n" + tc.first))

			// Act
			p.resizeScreen(30, 10)
			p.write([]byte(tc.second))

			// Assert
			want := []string{"1", "2", "3", "4", "5", "red", "", "", "", ""}
			if got := paneRows(p); !slices.Equal(got, want) {
				t.Errorf("pane shows %q, want %q", got, want)
			}
			if p.title != tc.title {
				t.Errorf("title is %q, want %q", p.title, tc.title)
			}
		})
	}
}

func TestResizeKeepsTheLastCharacterOfAFullRow(t *testing.T) {
	// Arrange: the last row is full, so the cursor waits on its last character.
	p := newProgramPane(t, 10, 4, 0)
	p.write([]byte(strings.Repeat("OLD\r\n", 20) + "\x1b[H\x1b[2J1\r\n2\r\n3\r\nabcdefghij"))

	// Act
	p.resizeScreen(10, 8)
	p.write([]byte("K"))

	// Assert
	if got, want := paneRows(p)[:5], []string{"1", "2", "3", "abcdefghij", "K"}; !slices.Equal(got, want) {
		t.Errorf("pane shows %q, want %q", got, want)
	}
}

func TestShellKeepsItsCursorShapeWhenVLeftNone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		shape int
		want  bool
	}{
		{name: "no program asked for a shape", shape: 0, want: false},
		{name: "a program left a bar", shape: 6, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			m := &mux{cursorShape: tc.shape}

			// Act
			reset := strings.Contains(m.exitSequence(), "\x1b[0 q")

			// Assert
			if reset != tc.want {
				t.Errorf("v resets the cursor shape at its end: %v, want %v", reset, tc.want)
			}
		})
	}
}
