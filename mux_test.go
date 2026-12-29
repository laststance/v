package main

import (
	"bytes"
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
	awaiting := " ←/→ focus  s split  -/+ width  x close" + strings.Repeat(" ", 31) + "│"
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
	if got, want := drawBottomRow(), " s split  x close"; got != want {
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
