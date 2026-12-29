package main

import (
	"bytes"
	"errors"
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

	"charm.land/cvt"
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
	bell        bool   // the program rang the bell; handleOutput passes it on
	clipboard   string // text the program copied, set by noteClipboard for handleOutput
	repeated    string // the character a REP sequence repeats, set by noteRepeat for write
	repeats     int    // how many copies write still has to print
	stopped     chan struct{}
	exited      chan struct{}
	outputDone  chan struct{}
	repliesDone chan struct{}
	wakeWriter  chan struct{}
	writeMu     sync.Mutex
	queued      bytes.Buffer
}

// paneEvent carries PTY output or a shell exit to the single owner of the layout.
type paneEvent struct {
	pane   *pane
	output []byte
	exited bool
}

// reflowHistory is how many lines above the screen each pane keeps. Narrowing a pane wraps its text
// onto more rows and pushes the top ones off; this brings them back when the pane widens again.
const reflowHistory = 200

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
	p.screen.SetScrollbackSize(reflowHistory)
	p.screen.SetCallbacks(cvt.Callbacks{
		Bell:             func() { p.bell = true },
		WorkingDirectory: p.noteDirectory,
		WriteClipboard:   p.noteClipboard,
		EnableMode:       func(mode ansi.Mode) { p.noteMode(mode, true) },
		DisableMode:      func(mode ansi.Mode) { p.noteMode(mode, false) },
	})
	p.screen.RegisterCsiHandler('b', p.noteRepeat)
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

// noteRepeat records a REP sequence (CSI Ps b) for write to print. The emulator's own handler
// remembers only one-byte characters, so it would turn "─" plus REP into copies of an older letter.
func (p *pane) noteRepeat(params ansi.Params) bool {
	at := p.screen.CursorPosition()
	x := at.X - 1
	// A wide character leaves zero-width cells after its first cell.
	for x > 0 && p.screen.CellAt(x, at.Y) != nil && p.screen.CellAt(x, at.Y).Width == 0 {
		x--
	}
	cell := p.screen.CellAt(x, at.Y)
	if cell == nil {
		return true
	}
	count, _, _ := params.Param(0, 1)
	// More copies than the screen has cells cannot change what is visible, only stall v.
	p.repeated, p.repeats = cell.Content, min(max(1, count), p.screen.Width()*p.screen.Height())
	return true
}

// write feeds shell output to the emulator, printing each REP where it occurs in the stream.
// handleOutput calls it for every PTY read.
func (p *pane) write(output []byte) {
	for start, i := 0, 0; i < len(output); i++ {
		// REP can only end at a 'b' that follows its count or "["; both may be in the previous read.
		mayEndRepeat := output[i] == 'b' && (i == 0 || output[i-1] == '[' || output[i-1] >= '0' && output[i-1] <= '9')
		if !mayEndRepeat && i < len(output)-1 {
			continue
		}
		p.screen.Write(output[start : i+1])
		start = i + 1
		if p.repeats > 0 {
			p.screen.WriteString(strings.Repeat(p.repeated, p.repeats))
			p.repeats = 0
		}
	}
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

// sendWheel forwards a wheel tick to an app that reads the mouse. For a full-screen app that does
// not, it sends an arrow key, as Terminal.app does when no program captures the mouse.
func (p *pane) sendWheel(ev mouseEvent) {
	if p.capturesMouse() || !p.screen.IsAltScreen() {
		p.sendMouse(ev)
		return
	}
	arrow := byte('A')
	switch ev.button & (mouseWheelBit | mouseButtonMask) {
	case mouseWheelBit:
	case mouseWheelBit | 1:
		arrow = 'B'
	default: // horizontal wheel
		return
	}
	introducer := byte('[')
	if p.cursorKeys {
		introducer = 'O'
	}
	p.send([]byte{'\x1b', introducer, arrow})
}

// readOutput sends independent PTY reads to the compositor in arrival order.
func (p *pane) readOutput(events chan<- paneEvent) {
	defer close(p.outputDone)
	for {
		buf := make([]byte, 16*1024)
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

// writeInput is the sole writer to the PTY, preserving key, paste, and reply order.
func (p *pane) writeInput() {
	for {
		select {
		case <-p.stopped:
			return
		case <-p.wakeWriter:
			p.writeMu.Lock()
			pending := p.queued
			p.queued = bytes.Buffer{}
			p.writeMu.Unlock()
			if _, err := pending.WriteTo(p.master); err != nil {
				return
			}
		}
	}
}

// close hangs up this pane's foreground job and shell, then releases its descriptors.
func (p *pane) close() {
	close(p.stopped)
	if group, err := unix.IoctlGetInt(int(p.master.Fd()), unix.TIOCGPGRP); err == nil && group > 1 {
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
	p.screen.Resize(width, height)
	return nil
}
