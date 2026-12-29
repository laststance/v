package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// A pane owns one interactive shell, its controlling PTY, and its terminal screen.
type pane struct {
	screen      *cvt.Emulator
	master      *os.File
	cmd         *exec.Cmd
	directory   string
	weight      int
	offset      int
	visible     bool
	bracketed   bool
	cursorKeys  bool
	mouseX10    bool
	mouseNormal bool
	mouseButton bool
	mouseAny    bool
	mouseSGR    bool
	focusEvents bool
	bell        bool         // the program rang the bell; handleOutput passes it on
	clipboard   string       // text the program copied, set by noteClipboard for handleOutput
	askedColors bool         // the program asked for the host's colors; handleOutput asks the host again
	title       string       // the window title the program set; draw passes on the focused pane's
	repeated    string       // the character a REP sequence repeats, set by noteRepeat for finishStep
	repeats     int          // how many copies finishStep still has to print
	eraseAll    bool         // the program erased the whole screen, set by noteErase for finishStep
	cleared     bool         // it did so with CSI 2 J, so older text must not come back
	cutWrap     bool         // the row above no longer goes on in the cursor's row, set by noteErase for finishStep
	unfinished  []byte       // the start of a UTF-8 character whose other bytes come with the next read
	sequence    *ansi.Parser // where output stands in an escape sequence, which cvt does not tell; see noteText
	lastPrinted rune         // the character left of the cursor, or 0 when the cursor may have moved since
	scrolledOff int          // how many lines have left the top of the screen; see topLine
	clearedAt   int          // the first line after the program cleared the screen, 0 when nothing is above it; see hideCleared
	stopped     chan struct{}
	exited      chan struct{}
	outputDone  chan struct{}
	repliesDone chan struct{}
	wakeWriter  chan struct{}
	writeMu     sync.Mutex
	queued      bytes.Buffer
	pauseAt     int  // how much of queued goes out before the pause that pauseInput asked for
	pausing     bool // whether writeInput still owes that pause
}

// paneEvent carries PTY output or a shell exit to the single owner of the layout.
type paneEvent struct {
	pane   *pane
	output []byte
	exited bool
}

const (
	// historyLines is how many lines above the screen each pane keeps at least. The wheel and Ctrl+G Up
	// show them, and they come back when a pane that got smaller grows again.
	historyLines = 1000
	// maxRead is the most output that one read hands to write.
	maxRead = 16 * 1024
	// historyLimit leaves room for one read full of newlines. At the limit cvt drops an old line for
	// each new one, so its count would no longer tell write how many lines left the screen.
	historyLimit = 2*historyLines + maxRead
)

// latePressPause is how long writeInput waits between a button press that v held back and the motion
// that follows. Neovim reads both at once otherwise, and starts the drag where the motion ended.
const latePressPause = 10 * time.Millisecond

// unsupportedModes are the private modes cvt knows but v cannot honor. v sends the mouse in cells,
// not pixels, and noteRepeat needs the live screen, which synchronized output hides.
var unsupportedModes = []ansi.DECMode{ansi.ModeMouseExtSgrPixel, ansi.ModeSynchronizedOutput}

// openPane starts a shell with its true dimensions before its first prompt is drawn.
func openPane(shell, directory string, width, height int, events chan<- paneEvent) (*pane, error) {
	cmd := exec.Command(shell)
	cmd.Dir = directory
	cmd.Env = append(cmd.Environ(), "TERM=xterm-256color", "TERM_PROGRAM=v")
	master, err := pty.StartWithSize(cmd, windowSize(width, height))
	if err != nil {
		return nil, err
	}
	// A pollable descriptor lets closing a pane interrupt blocked PTY writes and reads.
	fd, err := unix.FcntlInt(master.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err == nil {
		err = unix.SetNonblock(fd, true)
		if err != nil {
			unix.Close(fd)
		}
	}
	master.Close()
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
	p := &pane{
		screen: cvt.NewEmulator(width, height), master: os.NewFile(uintptr(fd), "v-pty"),
		cmd: cmd, directory: directory, weight: width, stopped: make(chan struct{}),
		exited: make(chan struct{}), outputDone: make(chan struct{}), repliesDone: make(chan struct{}),
		wakeWriter: make(chan struct{}, 1),
	}
	p.watchScreen()
	go p.readOutput(events)
	go p.writeInput()
	go p.readReplies()
	go func() {
		cmd.Wait()
		close(p.exited)
		// A copy or bell written just before the exit goes first. A background job can keep the PTY
		// open for longer, so do not wait for the end of its output.
		select {
		case <-p.outputDone:
		case <-time.After(100 * time.Millisecond):
		}
		select {
		case events <- paneEvent{pane: p, exited: true}:
		case <-p.stopped:
		}
	}()
	return p, nil
}

// watchScreen connects the emulator to the pane before the first output. openPane calls it once.
func (p *pane) watchScreen() {
	p.screen.SetScrollbackSize(historyLimit)
	p.screen.SetCallbacks(cvt.Callbacks{
		Bell:             func() { p.bell = true },
		WorkingDirectory: p.noteDirectory,
		WriteClipboard:   p.noteClipboard,
		Title:            func(title string) { p.title = title },
		EnableMode:       func(mode ansi.Mode) { p.noteMode(mode, true) },
		DisableMode:      func(mode ansi.Mode) { p.noteMode(mode, false) },
	})
	p.screen.RegisterCsiHandler('b', p.noteRepeat)
	p.screen.RegisterCsiHandler('J', p.noteErase)
	p.screen.RegisterOscHandler(10, p.noteColorQuery)
	p.screen.RegisterOscHandler(11, p.noteColorQuery)
	p.hideUnsupported()
}

// windowSize translates the layout's columns and rows to a PTY window size.
func windowSize(width, height int) *pty.Winsize {
	return &pty.Winsize{Cols: uint16(width), Rows: uint16(height)}
}

// hideUnsupported stops cvt from promising programs what v cannot deliver: v draws only text and
// passes on keys as the host encodes them. openPane calls it once. cvt runs the handler registered
// last first, and a handler that returns true keeps cvt's own from running.
func (p *pane) hideUnsupported() {
	ignoreCSI := func(ansi.Params) bool { return true }
	ignoreDCS := func(ansi.Params, []byte) bool { return true }
	// Key encodings: the kitty keyboard and modifyOtherKeys queries.
	p.screen.RegisterCsiHandler(ansi.Command('?', 0, 'u'), ignoreCSI)
	p.screen.RegisterCsiHandler(ansi.Command('?', 0, 'm'), ignoreCSI)
	// Images: kitty graphics, sixel, and the sixel limits query.
	p.screen.RegisterApcHandler(func([]byte) bool { return true })
	p.screen.RegisterDcsHandler(ansi.Command(0, 0, 'q'), ignoreDCS)
	p.screen.RegisterCsiHandler(ansi.Command('?', 0, 'S'), ignoreCSI)
	// 24-bit color: Neovim turns it on after either reply, but only the host knows if it works.
	p.screen.RegisterDcsHandler(ansi.Command(0, '+', 'q'), ignoreDCS)
	p.screen.RegisterDcsHandler(ansi.Command(0, '$', 'q'), ignoreDCS)
	// The 256-color palette: cvt would answer with its own colors instead of the host's.
	p.screen.RegisterOscHandler(4, func([]byte) bool { return true })
	p.screen.RegisterOscHandler(104, func([]byte) bool { return true })
	p.screen.RegisterCsiHandler('c', p.reportAttributes)
	p.screen.RegisterCsiHandler(ansi.Command('?', '$', 'p'), p.reportUnsupportedMode)
	p.screen.RegisterCsiHandler(ansi.Command('?', 0, 'h'), dropUnsupportedModes)
	p.screen.RegisterCsiHandler(ansi.Command('?', 0, 'l'), dropUnsupportedModes)
}

// reportAttributes answers a device attributes query (DA1) like cvt, but without sixel graphics.
func (p *pane) reportAttributes(params ansi.Params) bool {
	if n, _, _ := params.Param(0, 0); n != 0 {
		return false
	}
	// VT220, 132 columns, ANSI color, rectangular editing, clipboard writes.
	io.WriteString(p.screen.InputPipe(), ansi.PrimaryDeviceAttributes(62, 1, 22, 28, 52))
	return true
}

// reportUnsupportedMode answers a mode query (DECRQM) for a mode that v hides from programs.
func (p *pane) reportUnsupportedMode(params ansi.Params) bool {
	n, _, _ := params.Param(0, 0)
	mode := ansi.DECMode(n)
	if !slices.Contains(unsupportedModes, mode) {
		return false
	}
	io.WriteString(p.screen.InputPipe(), ansi.ReportMode(mode, ansi.ModeNotRecognized))
	return true
}

// dropUnsupportedModes blanks the modes v hides, then lets cvt set or reset the others in the sequence.
func dropUnsupportedModes(params ansi.Params) bool {
	for i, param := range params {
		if slices.Contains(unsupportedModes, ansi.DECMode(param.Param(0))) {
			params[i] = parser.MissingParam
		}
	}
	return false
}

// noteClipboard keeps the text a program copies with OSC 52 for handleOutput to pass on. Only the
// last copy in one read counts, so a flood of them cannot stall v. cvt ignores requests to read the
// clipboard, because no callback answers them.
func (p *pane) noteClipboard(selection byte, data []byte) {
	// The other selections are X11's; writing them here would replace the clipboard by surprise.
	if selection == 'c' && len(data) > 0 {
		p.clipboard = string(data)
	}
}

// noteRepeat records a REP sequence (CSI Ps b) for finishStep to print. The emulator's own handler
// remembers only one-byte characters, so it would turn "─" plus REP into copies of an older letter.
func (p *pane) noteRepeat(params ansi.Params) bool {
	_, cell := p.cellBeforeCursor()
	if cell == nil {
		return true
	}
	count, _, _ := params.Param(0, 1)
	// More copies than the screen has cells cannot change what is visible, only stall v.
	p.repeated, p.repeats = cell.Content, min(max(1, count), p.screen.Width()*p.screen.Height())
	return true
}

// noteErase watches for the two erase sequences (ED) that need more than cvt does. finishStep does the
// rest once the sequence is over.
func (p *pane) noteErase(params ansi.Params) bool {
	if p.screen.IsAltScreen() {
		return false
	}
	at := p.screen.CursorPosition()
	n, _, _ := params.Param(0, 0)
	switch {
	case p.eraseAll:
		// finishStep sent this one.
	case n == 2, n == 0 && at.X == 0 && at.Y == 0:
		// cvt would save the screen above the pane first. The cleared text came back from there when the
		// pane got shorter and then taller.
		// A shell in a short pane also erases from the first row, to draw its prompt again. The output
		// above that is not cleared.
		p.eraseAll, p.cleared = true, n == 2
		return true
	case n == 0 && at.X == 0:
		p.cutWrap = true
	}
	return false
}

// noteColorQuery sees a program ask for the text or background color (OSC 10 and 11). cvt answers with
// the colors v knows; handleOutput then asks the host, in case the window changed them.
func (p *pane) noteColorQuery(data []byte) bool {
	p.askedColors = p.askedColors || bytes.HasSuffix(data, []byte(";?"))
	return false
}

// write feeds shell output to the emulator. handleOutput calls it for every PTY read.
//
// It goes in steps, because some sequences and characters need work right after them that cvt does not
// do: see stepLength, joinLast, and finishStep.
func (p *pane) write(output []byte) {
	if len(p.unfinished) > 0 {
		output = append(p.unfinished, output...)
	}
	// A read can end in the middle of a character. cvt would print what comes before it too early.
	whole := len(output) - unfinishedLength(output)
	p.unfinished = bytes.Clone(output[whole:])
	output = output[:whole]

	for len(output) > 0 {
		n := stepLength(output)
		before := p.screen.ScrollbackLen()
		step := output[p.joinLast(output[:n]):n]
		p.screen.Write(step)
		p.noteText(step)
		// The count drops when a program clears the history (CSI 3 J). Nothing scrolled off then.
		p.scrolledOff += max(0, p.screen.ScrollbackLen()-before)
		p.finishStep()
		output = output[n:]
	}
	if p.screen.ScrollbackLen() >= 2*historyLines {
		p.screen.SetScrollbackSize(historyLines)
		p.screen.SetScrollbackSize(historyLimit)
	}
}

// noteText follows output through escape sequences to learn which character it printed last. A color
// change or a window title keeps that character; whatever may move the cursor forgets it. write calls
// it for every step.
func (p *pane) noteText(step []byte) {
	if p.sequence == nil {
		p.sequence = ansi.NewParser()
		p.sequence.SetDataSize(1) // only the state matters, not what a sequence holds
	}
	for len(step) > 0 {
		before := p.sequence.State()
		if r, size := utf8.DecodeRune(step); before == parser.GroundState && r >= ' ' && r != 0x7f && r != utf8.RuneError {
			p.lastPrinted, step = r, step[size:]
			continue
		}
		p.sequence.Advance(step[0])
		if p.sequence.State() == parser.GroundState {
			color := step[0] == 'm' && (before == parser.CsiEntryState || before == parser.CsiParamState)
			titleEnd := before == parser.OscStringState || before == parser.EscapeState && step[0] == '\\'
			if !color && !titleEnd {
				p.lastPrinted = 0
			}
		}
		step = step[1:]
	}
}

// unfinishedLength counts the bytes at the end of b that start a UTF-8 character without finishing it.
func unfinishedLength(b []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		if tail := b[len(b)-n:]; utf8.RuneStart(tail[0]) {
			if utf8.FullRune(tail) {
				return 0
			}
			return n
		}
	}
	return 0
}

// stepLength measures how much of b write can give to cvt at once.
//
// A step ends after what may be the end of REP ("b") or ED ("J"), because finishStep has to act before
// the text that follows. It also ends before a half-width voiced mark (ﾞ or ﾟ): cvt would join the mark
// to the kana and count one cell, but terminals draw two.
func stepLength(b []byte) int {
	for i, c := range b {
		switch {
		case c == 'b' || c == 'J':
			// The parameters or "[" before it may be in the previous read.
			if i == 0 || b[i-1] == '[' || b[i-1] >= '0' && b[i-1] <= '?' {
				return i + 1
			}
		case i > 0 && isHalfWidthMark(b[i:]):
			return i
		}
	}
	return len(b)
}

// isHalfWidthMark reports whether b starts with ﾞ (U+FF9E) or ﾟ (U+FF9F).
func isHalfWidthMark(b []byte) bool {
	return bytes.HasPrefix(b, []byte("\uff9e")) || bytes.HasPrefix(b, []byte("\uff9f"))
}

// joinLast prints the start of a step together with the character before it when both make up one
// character, such as "か" and a combining dakuten that came with the next read. It returns how many
// bytes of the step that took. write calls it for every step.
func (p *pane) joinLast(step []byte) int {
	// No combining mark comes before U+0300.
	if step[0] < 0xcc || isHalfWidthMark(step) || p.lastPrinted == 0 {
		return 0
	}
	// The last read may have ended inside a window title, whose text is not for the screen.
	if p.sequence.State() != parser.GroundState {
		return 0
	}
	x, cell := p.cellBeforeCursor()
	if cell == nil || !strings.HasSuffix(cell.Content, string(p.lastPrinted)) {
		return 0
	}
	last := cell.Content
	joined, _ := ansi.FirstGraphemeCluster(last+string(step), ansi.GraphemeWidth)
	if len(joined) <= len(last) {
		return 0
	}
	// Print over the old cell. The cursor ends up after the character, as if it had come in one piece.
	fmt.Fprintf(p.screen, "\x1b[%dG%s", x+1, joined)
	return len(joined) - len(last)
}

// cellBeforeCursor finds the cell of the character that the program printed last.
func (p *pane) cellBeforeCursor() (int, *uv.Cell) {
	at := p.screen.CursorPosition()
	start := func(x int) (int, *uv.Cell) {
		// A wide character leaves zero-width cells after its first cell.
		for x > 0 && p.screen.CellAt(x, at.Y) != nil && p.screen.CellAt(x, at.Y).Width == 0 {
			x--
		}
		return x, p.screen.CellAt(x, at.Y)
	}
	// After a character at the right edge the cursor stays on it until the next one wraps.
	if x, cell := start(at.X); p.lastPrinted != 0 && cell != nil && x+cell.Width >= p.screen.Width() && strings.HasSuffix(cell.Content, string(p.lastPrinted)) {
		return x, cell
	}
	return start(at.X - 1)
}

// finishStep does what noteRepeat and noteErase asked for. write calls it after every step.
func (p *pane) finishStep() {
	if p.repeats > 0 {
		before := p.screen.ScrollbackLen()
		p.screen.WriteString(strings.Repeat(p.repeated, p.repeats))
		p.scrolledOff += p.screen.ScrollbackLen() - before
		p.repeats = 0
	}
	if p.eraseAll {
		// Erase above and below the cursor, which saves nothing. The last sequence then finds an empty
		// screen, and only tells cvt that the text above the pane does not go on in it.
		p.screen.WriteString("\x1b[1J\x1b[J\x1b[2J")
		p.eraseAll = false
		if p.cleared {
			p.clearedAt = p.scrolledOff
		}
	}
	if p.cutWrap {
		p.cutWrap = false
		p.endRowAbove()
	}
	p.hideCleared()
}

// hideCleared keeps the text from before a clear off the screen. cvt fills a pane that grows from its
// history, and nothing there marks the clear, so scroll what is older off again.
//
// finishStep and resizeScreen call it. It waits for a later step while a program is in the middle of a
// sequence or on the alternate screen, and while the cursor is in the last column: there it may wait to
// wrap, and moving it would make the next character overwrite the last one.
func (p *pane) hideCleared() {
	rows := p.clearedAt - p.scrolledOff
	if rows <= 0 || p.screen.IsAltScreen() || p.sequence.State() != parser.GroundState || p.screen.CursorPosition().X == p.screen.Width()-1 {
		return
	}
	before := p.screen.ScrollbackLen()
	// The cursor goes up with its text.
	fmt.Fprintf(p.screen, "\x1b[%dS\x1b[%dA", rows, rows)
	p.scrolledOff += p.screen.ScrollbackLen() - before
}

// endRowAbove makes cvt forget that the row above the cursor goes on in the cursor's row.
//
// zsh draws its prompt again by erasing from the start of a row. The row above still counted as the
// first half of that prompt, so widening the pane joined the two, and zsh then erased a line of output.
// Erasing the last cell of a row is the only thing that resets this in cvt, so put the cell back after.
func (p *pane) endRowAbove() {
	at := p.screen.CursorPosition()
	last := p.screen.Width() - 1
	x := last
	if cell := p.screen.CellAt(x, at.Y-1); x > 0 && cell != nil && cell.Width == 0 {
		x-- // the second half of a wide character
	}
	cell := p.screen.CellAt(x, at.Y-1)
	if cell == nil {
		return
	}
	kept := *cell
	fmt.Fprintf(p.screen, "\x1b[%d;%dH\x1b[X\x1b[%d;1H", at.Y, last+1, at.Y+1)
	p.screen.SetCell(x, at.Y-1, &kept)
}

// topLine is the number of the line in the pane's first row, counting every line since the shell
// started. Unlike a row, the number stays with its text when the pane scrolls.
func (p *pane) topLine() int { return p.scrolledOff - p.screen.ScrollOffset() }

// cellOn returns the cell at column x of a line that topLine counts, or nil when there is none.
func (p *pane) cellOn(x, line int) *uv.Cell {
	row := line - p.scrolledOff
	if row < 0 {
		return p.screen.ScrollbackCellAt(x, p.screen.ScrollbackLen()+row)
	}
	return p.screen.CellAt(x, row)
}

// scrollBy moves the view lines up into the history, or down when negative, and reports whether it
// moved. The wheel and Ctrl+G Up and Down end here.
func (p *pane) scrollBy(lines int) bool {
	before := p.screen.ScrollOffset()
	p.screen.SetScrollOffset(before + lines)
	return p.screen.ScrollOffset() != before
}

// foregroundGroup returns the process group that the pane's keys go to, or 0 when there is none.
// close and workingDirectory call it.
func (p *pane) foregroundGroup() int {
	group := 0
	// File.Fd could make the PTY blocking again, and then close would wait for the next output.
	if conn, err := p.master.SyscallConn(); err == nil {
		conn.Control(func(fd uintptr) {
			if id, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP); err == nil && id > 1 {
				group = id
			}
		})
	}
	return group
}

// workingDirectory returns where the program in front runs, for a new pane and for followDirectory.
func (p *pane) workingDirectory() string {
	current := ""
	if group := p.foregroundGroup(); group > 0 {
		current = processDirectory(group)
	}
	if current == "" {
		// The first program of a pipeline may be gone, or belong to another user.
		current = processDirectory(p.cmd.Process.Pid)
	}
	// Prefer the shell's own name for the same directory, because it keeps symlinks such as /tmp.
	if current != "" && !sameDirectory(current, p.directory) {
		p.directory = current
	}
	return p.directory
}

// sameDirectory reports whether two paths lead to one directory.
func sameDirectory(a, b string) bool {
	if a == b {
		return true
	}
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// noteDirectory follows local OSC 7 shell notifications for subsequent splits.
func (p *pane) noteDirectory(raw string) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" || !filepath.IsAbs(u.Path) {
		return
	}
	host, _ := os.Hostname()
	if u.Host == "" || u.Host == "localhost" || u.Host == host {
		p.directory = u.Path
	}
}

// noteMode tracks child modes that affect how outer keyboard, mouse, and focus events are delivered.
func (p *pane) noteMode(mode ansi.Mode, enabled bool) {
	switch mode {
	case ansi.ModeBracketedPaste:
		p.bracketed = enabled
	case ansi.ModeCursorKeys:
		p.cursorKeys = enabled
	case ansi.ModeMouseX10:
		p.mouseX10 = enabled
	case ansi.ModeMouseNormal:
		p.mouseNormal = enabled
	case ansi.ModeMouseButtonEvent:
		p.mouseButton = enabled
	case ansi.ModeMouseAnyEvent:
		p.mouseAny = enabled
	case ansi.ModeMouseExtSgr:
		p.mouseSGR = enabled
	case ansi.ModeFocusEvent:
		p.focusEvents = enabled
	}
}

// cursorShape returns the DECSCUSR number of the cursor the program asked for, or 0 for the host's own.
func (p *pane) cursorShape() int {
	style, blink := p.screen.CursorStyle()
	switch {
	case style == cvt.CursorBlock && blink:
		// This is also what cvt has when no program asked, and after a program resets the shape.
		return 0
	case blink:
		return 2*int(style) + 1
	}
	return 2*int(style) + 2
}

// capturesMouse reports whether the child program has asked for any mouse events.
func (p *pane) capturesMouse() bool {
	return p.mouseX10 || p.mouseNormal || p.mouseButton || p.mouseAny
}

// wantsMouse reports whether the child program in this pane has opted into this mouse event.
func (p *pane) wantsMouse(ev mouseEvent) bool {
	if p.mouseAny {
		return true
	}
	if p.mouseButton {
		return !ev.isMotion() || ev.button&mouseButtonMask != 3
	}
	if p.mouseNormal {
		return !ev.isMotion()
	}
	if p.mouseX10 {
		return ev.isPress()
	}
	return false
}

// sendMouse translates an outer-screen mouse event to pane-local coordinates for an opted-in child.
func (p *pane) sendMouse(ev mouseEvent) {
	if !p.wantsMouse(ev) {
		return
	}
	localX := ev.x - p.offset
	localY := ev.y
	if localX < 0 || localY < 0 || localX >= p.screen.Width() || localY >= p.screen.Height() {
		return
	}
	if p.mouseSGR {
		p.send([]byte(ansi.MouseSgr(ev.button, localX, localY, ev.release)))
		return
	}
	// Legacy X10 mouse coordinates fit in one raw byte only up to column/row 222 (0-based).
	if localX >= 223 || localY >= 223 || ev.button > 223 {
		return
	}
	b := ev.button
	if ev.release {
		b = (b &^ mouseButtonMask) | 3
	}
	p.send([]byte{'\x1b', '[', 'M', b + 32, byte(localX) + 33, byte(localY) + 33})
}

// wheelLines is how far one wheel tick moves the view of a shell pane.
const wheelLines = 3

// sendWheel forwards a wheel tick to an app that reads the mouse. For a full-screen app that does
// not, it sends an arrow key, as Terminal.app does when no program captures the mouse. Anywhere else it
// moves the view through the pane's history, and reports whether that changed the screen.
func (p *pane) sendWheel(ev mouseEvent) (moved bool) {
	if p.capturesMouse() {
		p.sendMouse(ev)
		return false
	}
	arrow, lines := byte('A'), wheelLines
	switch ev.button & (mouseWheelBit | mouseButtonMask) {
	case mouseWheelBit:
	case mouseWheelBit | 1:
		arrow, lines = 'B', -wheelLines
	default: // horizontal wheel
		return false
	}
	if !p.screen.IsAltScreen() {
		return p.scrollBy(lines)
	}
	introducer := byte('[')
	if p.cursorKeys {
		introducer = 'O'
	}
	p.send([]byte{'\x1b', introducer, arrow})
	return false
}

// readOutput sends independent PTY reads to the compositor in arrival order.
func (p *pane) readOutput(events chan<- paneEvent) {
	defer close(p.outputDone)
	for {
		buf := make([]byte, maxRead)
		n, err := p.master.Read(buf)
		if n > 0 {
			select {
			case events <- paneEvent{pane: p, output: buf[:n]}:
			case <-p.stopped:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// readReplies sends VT query replies back to the process that asked for them.
func (p *pane) readReplies() {
	defer close(p.repliesDone)
	buf := make([]byte, 4096)
	for {
		n, err := p.screen.Read(buf)
		if n > 0 {
			p.send(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// send queues input so a pane that stops reading cannot freeze its neighbors.
func (p *pane) send(data []byte) {
	p.writeMu.Lock()
	p.queued.Write(data)
	p.writeMu.Unlock()
	select {
	case p.wakeWriter <- struct{}{}:
	default:
	}
}

// pauseInput makes writeInput wait for latePressPause before it writes what send queues from now on.
// continueGrab calls it after a press that it held back.
func (p *pane) pauseInput() {
	p.writeMu.Lock()
	p.pauseAt, p.pausing = p.queued.Len(), true
	p.writeMu.Unlock()
}

// writeInput is the sole writer to the PTY, preserving key, paste, and reply order.
func (p *pane) writeInput() {
	for {
		select {
		case <-p.stopped:
			return
		case <-p.wakeWriter:
			p.writeMu.Lock()
			pending, pauseAt, pausing := p.queued, p.pauseAt, p.pausing
			p.queued, p.pausing = bytes.Buffer{}, false
			p.writeMu.Unlock()
			if pausing {
				if _, err := p.master.Write(pending.Next(pauseAt)); err != nil {
					return
				}
				time.Sleep(latePressPause)
			}
			if _, err := pending.WriteTo(p.master); err != nil {
				return
			}
		}
	}
}

// close hangs up this pane's foreground job and shell, then releases its descriptors.
func (p *pane) close() {
	close(p.stopped)
	if group := p.foregroundGroup(); group > 0 {
		unix.Kill(-group, syscall.SIGHUP)
	}
	p.cmd.Process.Signal(syscall.SIGHUP)
	p.master.Close()
	// Closing the reply pipe first wakes Read before the emulator is disposed.
	p.screen.InputPipe().(io.Closer).Close()
	<-p.repliesDone
	p.screen.Close()
	select {
	case <-p.exited:
	case <-time.After(300 * time.Millisecond):
		p.cmd.Process.Kill()
		<-p.exited
	}
}

// resize keeps the child application's reported size in sync with its emulator.
func (p *pane) resize(width, height int) error {
	if p.screen.Width() == width && p.screen.Height() == height {
		return nil
	}
	if err := pty.Setsize(p.master, windowSize(width, height)); err != nil && !errors.Is(err, syscall.EIO) {
		return err
	}
	p.resizeScreen(width, height)
	return nil
}

// resizeScreen gives the emulator its new size. The rows a person reads in the history stay in view, and
// what a program cleared stays away. resize calls it.
func (p *pane) resizeScreen(width, height int) {
	var view, cleared textPlace
	offset := p.screen.ScrollOffset()
	if offset > 0 {
		view = p.placeOf(-offset)
	}
	if row := p.clearedAt - p.scrolledOff; row <= -p.screen.ScrollbackLen() {
		p.clearedAt = 0 // nothing older is left that could come back
	} else {
		cleared = p.placeOf(row)
	}
	before, sameWidth := p.screen.ScrollbackLen(), width == p.screen.Width()
	p.screen.Resize(width, height)
	// Rows that moved between the screen and the history keep their line number.
	p.scrolledOff += p.screen.ScrollbackLen() - before
	switch {
	case p.clearedAt == 0:
	case !p.screen.IsAltScreen():
		p.clearedAt = p.scrolledOff + p.rowOf(cleared)
		p.hideCleared()
	case !sameWidth:
		// The lines wrapped again out of sight, so their numbers mean nothing now.
		p.clearedAt = 0
	}
	if offset > 0 {
		p.screen.SetScrollOffset(-p.rowOf(view))
	}
}

// textPlace is a place in the text that a new width does not change. It counts from the cursor, because
// cvt keeps the cursor on its character when it wraps the text again.
type textPlace struct {
	ends  int // how many lines end between the place and the cursor
	cells int // how far into its line the place is
}

// placeOf returns the place where a row starts. Rows above the screen are negative. resizeScreen calls it
// before a size change, and rowOf after it.
func (p *pane) placeOf(row int) textPlace {
	var place textPlace
	for y := row; y < p.screen.CursorPosition().Y; y++ {
		if p.endsLine(y) {
			place.ends++
		}
	}
	for y := row - 1; y >= -p.screen.ScrollbackLen() && !p.endsLine(y); y-- {
		place.cells += p.rowCells(y)
	}
	return place
}

// rowOf returns the row that shows a place, or the oldest row when the history no longer has it.
func (p *pane) rowOf(place textPlace) int {
	row := p.screen.CursorPosition().Y
	for ; row > -p.screen.ScrollbackLen(); row-- {
		if p.endsLine(row - 1) {
			if place.ends == 0 {
				break // the first row of the line
			}
			place.ends--
		}
	}
	for ; place.cells >= p.rowCells(row) && !p.endsLine(row); row++ {
		place.cells -= p.rowCells(row)
	}
	return row
}

// endsLine reports whether a line of text ends with a row, so that it does not wrap into the next one.
func (p *pane) endsLine(row int) bool {
	return strings.Contains(p.screen.Text(uv.Pos(p.screen.Width()-1, row), uv.Pos(0, row+1)), "\n")
}

// rowCells is how many cells of text a row that wraps holds. A wide character that did not fit leaves the
// last cell empty.
func (p *pane) rowCells(row int) int {
	width := p.screen.Width()
	last, next := p.cellOn(width-1, p.scrolledOff+row), p.cellOn(0, p.scrolledOff+row+1)
	if next != nil && next.Width > 1 && (last == nil || last.Content == " ") {
		return width - 1
	}
	return width
}
