package main

import (
	"os"
	"slices"

	"github.com/charmbracelet/x/ansi"
)

const minSplitWidth = 4

// mux owns the column order, input focus, and visible state on one event loop.
type mux struct {
	panes           []*pane
	active          int
	columns         int
	rows            int
	shell           string
	events          chan paneEvent
	done            chan struct{}
	dirty           bool
	awaiting        bool
	message         string
	pasteTarget     *pane
	pasteWrapped    bool
	previous        []string
	cursor          string
	mouseTracking   bool
	grab            *mouseGrab
	selection       *selection
	pendingOSC52    string
	copyToClipboard func(string)
}

// mouseGrab ties a held button to the pane it was pressed in, so that pane sees the whole drag
// even when the pointer leaves it. handleMouse creates it on a press and drops it on the release.
type mouseGrab struct {
	pane     *pane
	press    mouseEvent
	withheld bool // the press only focused the pane so far; the app has not seen it
}

// newMux prepares the workspace using the shell chosen by the user's login environment.
func newMux(columns, rows int) *mux {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	return &mux{
		columns: columns, rows: rows, shell: shell,
		events: make(chan paneEvent, 32), done: make(chan struct{}),
		copyToClipboard: systemClipboardCopy,
	}
}

// start opens both initial shells in the command's working directory.
func (m *mux) start() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	left := (m.columns - 1) / 2
	for _, width := range []int{left, m.columns - 1 - left} {
		p, err := openPane(m.shell, dir, width, m.splitHeight(), m.events)
		if err != nil {
			return err
		}
		m.panes = append(m.panes, p)
	}
	m.layout()
	return nil
}

// splitHeight reserves the controls row while keeping at least one shell row.
// New shells need this size before they join the layout and draw their first prompt.
func (m *mux) splitHeight() int { return max(1, m.rows-1) }

// height is the number of rows that layout and draw give each shell.
func (m *mux) height() int {
	if len(m.panes) == 1 {
		return m.rows
	}
	return m.splitHeight()
}

// layout scales the preferred widths to the outer TTY and notifies each visible shell.
func (m *mux) layout() {
	m.clearSelection()
	m.dirty = true
	cells := m.columns - len(m.panes) + 1
	compact := cells < len(m.panes)
	remainingWeight := 0
	for _, p := range m.panes {
		remainingWeight += p.weight
	}
	offset := 0
	for i, p := range m.panes {
		// In an unusually narrow window, keep every shell alive and show the focused one.
		p.visible = !compact || i == m.active
		if !p.visible {
			continue
		}
		width := m.columns
		if !compact {
			reserved := len(m.panes) - i - 1
			width = max(1, min((cells*p.weight+remainingWeight/2)/remainingWeight, cells-reserved))
			cells -= width
			remainingWeight -= p.weight
		}
		p.offset = offset
		if err := p.resize(width, m.height()); err != nil {
			m.message = err.Error()
		}
		offset += width + 1
	}
}

// rememberWidths makes the current column sizes the baseline for a manual layout change.
func (m *mux) rememberWidths() {
	if m.columns < 2*len(m.panes)-1 {
		return
	}
	for _, p := range m.panes {
		p.weight = p.screen.Width()
	}
}

// split opens a new shell to the right without restarting the focused shell or its job.
func (m *mux) split() {
	p := m.panes[m.active]
	width := p.screen.Width()
	if width < minSplitWidth*2+1 || m.columns < 2*len(m.panes)-1 {
		m.message = "No room to split"
		return
	}
	right := (width - 1) / 2
	added, err := openPane(m.shell, p.directory, right, m.splitHeight(), m.events)
	if err != nil {
		m.message = err.Error()
		return
	}
	m.rememberWidths()
	p.weight = width - 1 - right
	if p.focusEvents {
		p.send([]byte(ansi.Blur))
	}
	m.active++
	m.panes = slices.Insert(m.panes, m.active, added)
	m.layout()
}

// adjust transfers columns between the focused pane and its nearest neighbor.
func (m *mux) adjust(delta int) {
	if len(m.panes) < 2 || m.columns < 2*len(m.panes)-1 {
		return
	}
	neighbor := m.active + 1
	if neighbor == len(m.panes) {
		neighbor = m.active - 1
	}
	m.rememberWidths()
	p, other := m.panes[m.active], m.panes[neighbor]
	if delta < 0 {
		p, other = other, p
	}
	step := min(4, other.weight-minSplitWidth)
	if step > 0 {
		p.weight += step
		other.weight -= step
		m.layout()
	}
}

// remove gives the closed pane's space to a neighbor and preserves the remaining jobs.
func (m *mux) remove(index int) {
	m.rememberWidths()
	p := m.panes[index]
	if m.pasteTarget == p {
		m.pasteTarget = nil
	}
	if m.grab != nil && m.grab.pane == p {
		m.grab = nil
	}
	m.panes = slices.Delete(m.panes, index, index+1)
	if len(m.panes) > 0 {
		// A right-hand split gives its width and focus back to the pane on its left.
		neighbor := max(0, index-1)
		m.panes[neighbor].weight += p.weight + 1
		if m.active == index {
			m.active = neighbor
			if m.panes[neighbor].focusEvents {
				m.panes[neighbor].send([]byte(ansi.Focus))
			}
		} else if m.active > index {
			m.active--
		}
		m.layout()
	}
	p.close()
}

// splitVisible reports whether at least two panes are visible side by side.
func (m *mux) splitVisible() bool {
	visible := 0
	for _, p := range m.panes {
		if p.visible {
			visible++
			if visible > 1 {
				return true
			}
		}
	}
	return false
}

// paneAt returns the visible pane index containing outer 0-based cell (x, y), or -1.
func (m *mux) paneAt(x, y int) int {
	if x < 0 || y < 0 || y >= m.height() {
		return -1
	}
	for i, p := range m.panes {
		if !p.visible {
			continue
		}
		if x >= p.offset && x < p.offset+p.screen.Width() {
			return i
		}
	}
	return -1
}

// focus moves keyboard input to index and notifies panes that opted into focus events.
func (m *mux) focus(index int) {
	if index < 0 || index >= len(m.panes) || index == m.active {
		return
	}
	prev := m.panes[m.active]
	next := m.panes[index]
	m.active = index
	if prev.focusEvents {
		prev.send([]byte(ansi.Blur))
	}
	if next.focusEvents {
		next.send([]byte(ansi.Focus))
	}
}

// handleMouse focuses panes, forwards mouse events to opted-in children, and
// turns drags in ordinary shells into terminal selections.
func (m *mux) handleMouse(ev mouseEvent) {
	idx := m.paneAt(ev.x, ev.y)
	switch {
	case ev.isPrimaryPress():
		m.clearSelection()
		m.grab = nil
		if m.message != "" {
			m.message, m.dirty = "", true
		}
		if idx < 0 {
			return
		}
		focusChanged := idx != m.active
		if focusChanged {
			m.focus(idx)
			m.dirty = true
		}
		p := m.panes[idx]
		if !p.wantsMouse(ev) {
			m.beginSelection(p, ev.x, ev.y)
			return
		}
		// A plain click on an unfocused pane only focuses it; a drag delivers this press late.
		m.grab = &mouseGrab{pane: p, press: ev, withheld: focusChanged}
		if !focusChanged {
			p.sendMouse(ev)
		}
	case ev.isMotion() && m.selection != nil && m.selection.active:
		m.updateSelection(ev.x, ev.y)
	case ev.release && m.selection != nil && m.selection.active:
		m.finishSelection(ev.x, ev.y)
	case ev.isWheel():
		if idx >= 0 {
			m.panes[idx].sendWheel(ev)
		}
	case ev.isPress():
		if idx >= 0 && idx == m.active {
			m.grab = &mouseGrab{pane: m.panes[idx], press: ev}
			m.panes[idx].sendMouse(ev)
		}
	case m.grab != nil:
		m.continueGrab(ev)
	}
}

// continueGrab sends a drag or release to the pane that took the press, held inside its edges.
func (m *mux) continueGrab(ev mouseEvent) {
	g := m.grab
	if ev.release {
		m.grab = nil
	}
	if g.withheld {
		if ev.release || !g.pane.wantsMouse(ev) {
			return
		}
		g.withheld = false
		g.pane.sendMouse(g.press)
	}
	at := panePoint(g.pane, ev.x, ev.y)
	ev.x, ev.y = g.pane.offset+at.x, at.y
	g.pane.sendMouse(ev)
}

// handleOutput applies data only while the originating pane still belongs to this session.
func (m *mux) handleOutput(event paneEvent) {
	index := slices.Index(m.panes, event.pane)
	if index < 0 {
		return
	}
	if event.exited {
		m.remove(index)
		return
	}
	// Apps such as Claude Code redraw a spinner all the time. Keep a drag in progress, and keep
	// the finished highlight until the text under it is no longer the text that was copied.
	if s := m.selection; s != nil && s.pane == event.pane && !s.active {
		start, end := s.ordered()
		copied := selectionText(s.pane, start, end)
		event.pane.write(event.output)
		if selectionText(s.pane, start, end) != copied {
			m.clearSelection()
		}
	} else {
		event.pane.write(event.output)
	}
	m.dirty = true
}

// handleInput routes raw keys and complete commands. A paste stays with its original pane.
func (m *mux) handleInput(kind inputKind, data []byte) {
	if len(m.panes) == 0 {
		return
	}
	p := m.panes[m.active]
	if kind == shellInput {
		m.clearSelection()
		// Typing dismisses an error covering the single shell's bottom row.
		if len(m.panes) == 1 && m.message != "" {
			m.message, m.dirty = "", true
		}
		p.send(data)
		return
	}
	if kind == mouseInput {
		if ev, _, status := parseMouse(data); status == mouseComplete {
			m.handleMouse(ev)
		}
		return
	}
	m.awaiting, m.message, m.dirty = false, "", true
	m.clearSelection()
	switch kind {
	case commandPrefix:
		m.awaiting = true
	case focusLeft, focusRight:
		target := max(0, m.active-1)
		if kind == focusRight {
			target = min(len(m.panes)-1, m.active+1)
		}
		m.focus(target)
		m.layout()
	case splitPane:
		m.split()
	case closePane:
		m.remove(m.active)
	case narrowPane:
		m.adjust(-1)
	case widenPane:
		m.adjust(1)
	case beginPaste:
		m.pasteTarget, m.pasteWrapped = p, p.bracketed
		if m.pasteWrapped {
			p.send([]byte(pasteStart))
		}
	case pasteInput:
		if m.pasteTarget != nil {
			m.pasteTarget.send(data)
		}
	case endPaste:
		if m.pasteTarget != nil && m.pasteWrapped {
			m.pasteTarget.send([]byte(pasteEnd))
		}
		m.pasteTarget = nil
	}
}

// shutdown cleans up partially started sessions as well as a normal terminal disconnect.
func (m *mux) shutdown() {
	close(m.done)
	for _, p := range m.panes {
		p.close()
	}
}
