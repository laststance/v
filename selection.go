package main

import (
	"encoding/base64"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// cellPoint is a 0-based cell position. In a selection, y is a line that pane.topLine counts, so the
// point stays on its text when the pane scrolls.
type cellPoint struct {
	x int
	y int
}

// selection is the linear text range currently highlighted in one pane.
type selection struct {
	pane   *pane
	anchor cellPoint
	head   cellPoint
	active bool
	text   string // what the range held at the last motion, for finishLostDrag
	copied string // what this drag put on the clipboard, empty once something else is there
}

// panePoint clamps outer-screen coordinates to the pane's own cell grid.
func panePoint(p *pane, x, y int) cellPoint {
	return cellPoint{
		x: min(max(x-p.offset, 0), p.screen.Width()-1),
		y: min(max(y, 0), p.screen.Height()-1),
	}
}

// selectionPoint is the text position under outer-screen coordinates, inside the pane's edges.
func selectionPoint(p *pane, x, y int) cellPoint {
	point := panePoint(p, x, y)
	point.y += p.topLine()
	return point
}

// ordered returns the inclusive selection endpoints in reading order.
func (s *selection) ordered() (cellPoint, cellPoint) {
	if s.anchor.y < s.head.y || s.anchor.y == s.head.y && s.anchor.x <= s.head.x {
		return s.anchor, s.head
	}
	return s.head, s.anchor
}

// selectionCovers reports whether a cell lies inside the inclusive linear range.
func selectionCovers(start, end cellPoint, x, y int) bool {
	if y < start.y || y > end.y {
		return false
	}
	if start.y == end.y {
		return x >= start.x && x <= end.x
	}
	if y == start.y {
		return x >= start.x
	}
	if y == end.y {
		return x <= end.x
	}
	return true
}

// selectionCoversSpan reports whether any visible cell in a wide glyph's span is selected.
func selectionCoversSpan(start, end cellPoint, x, y, width int) bool {
	for dx := 0; dx < width; dx++ {
		if selectionCovers(start, end, x+dx, y) {
			return true
		}
	}
	return false
}

// selectionText extracts the text of a range the way the program printed it: rows that wrapped are one
// line. It drops the blank padding at each line end and the empty lines after the text.
func selectionText(p *pane, start, end cellPoint) string {
	lines := strings.Split(p.screen.Text(
		uv.Pos(start.x, start.y-p.scrolledOff),
		uv.Pos(end.x, end.y-p.scrolledOff),
	), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " ")
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// renderPane renders what a pane shows: its live screen, or a part of its history, with the selection
// highlighted. It copies the cells, so highlighting never changes the shell's screen. draw calls it.
func renderPane(p *pane, sel *selection) string {
	selected := sel != nil && sel.pane == p && sel.anchor != sel.head
	if !selected && p.screen.ScrollOffset() == 0 {
		return p.screen.Render()
	}
	var start, end cellPoint
	if selected {
		start, end = sel.ordered()
	}
	top := p.topLine()
	lines := make([]string, p.screen.Height())
	for y := range lines {
		row := uv.NewLine(p.screen.Width())
		for x := 0; x < len(row); x++ {
			span := 1
			if cell := p.cellOn(x, top+y); cell != nil {
				row[x] = *cell
				span = min(max(1, cell.Width), len(row)-x)
			}
			if selected && selectionCoversSpan(start, end, x, top+y, span) {
				row[x].Style.Attrs |= uv.AttrReverse
			}
		}
		lines[y] = row.Render()
	}
	return strings.Join(lines, "\n")
}

// osc52Copy encodes text for terminals that support clipboard writes.
func osc52Copy(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a"
}

// clearSelection drops stale highlights when output, input, or layout invalidates coordinates.
func (m *mux) clearSelection() {
	if m.selection != nil {
		m.selection = nil
		m.dirty = true
	}
}

// beginSelection starts a possible drag; a press-release without motion remains a plain click.
func (m *mux) beginSelection(p *pane, x, y int) {
	point := selectionPoint(p, x, y)
	m.selection = &selection{pane: p, anchor: point, head: point, active: true}
}

// updateSelection follows drag motion even outside the originating pane by clamping to its edge.
func (m *mux) updateSelection(x, y int) {
	if m.selection == nil || !m.selection.active {
		return
	}
	point := selectionPoint(m.selection.pane, x, y)
	if point != m.selection.head {
		m.selection.head = point
		start, end := m.selection.ordered()
		m.selection.text = selectionText(m.selection.pane, start, end)
		m.dirty, m.dragMoved = true, true
	}
}

// finishSelection copies the final range to the clipboard and leaves its highlight visible.
func (m *mux) finishSelection(x, y int) {
	if m.selection == nil || !m.selection.active {
		return
	}
	m.updateSelection(x, y)
	m.selection.active = false
	m.dirty = true
	if m.selection.anchor == m.selection.head {
		m.clearSelection()
		return
	}
	start, end := m.selection.ordered()
	m.copySelection(selectionText(m.selection.pane, start, end))
}

// copyRestingDrag copies the highlight of a drag that is still open. run calls it when the pointer has
// not moved for dragRest: when the release got lost, nothing else tells v that the drag is over, and
// the highlight already looks copied.
func (m *mux) copyRestingDrag() {
	if s := m.selection; s != nil && s.active && s.anchor != s.head {
		m.copySelection(s.text)
	}
}

// copySelection copies the text of the current drag, unless the drag already put that text there.
func (m *mux) copySelection(text string) {
	if text != m.selection.copied {
		m.copy(text)
		m.selection.copied = text
	}
}

// finishLostDrag copies a drag that is still open when other input arrives. Terminal.app sometimes
// drops the button release while the screen keeps updating. It copies the text from the last motion,
// because the program may have drawn over the range since. handleInput, handleMouse, endLostDrag, and
// keepDrag call it.
func (m *mux) finishLostDrag() {
	if m.selection == nil || !m.selection.active {
		return
	}
	m.selection.active = false
	// A click whose release was lost never selected anything.
	if m.selection.anchor == m.selection.head {
		m.clearSelection()
		return
	}
	m.copySelection(m.selection.text)
	// Do not leave a highlight on text that is not what was copied.
	start, end := m.selection.ordered()
	if selectionText(m.selection.pane, start, end) != m.selection.text {
		m.clearSelection()
	}
}

// copy puts text on the system clipboard, and on the host terminal's with the next frame (OSC 52).
// Drags and programs in a pane both end here.
func (m *mux) copy(text string) {
	if text == "" {
		return
	}
	if m.selection != nil {
		m.selection.copied = "" // copySelection sets it again when the text is its own
	}
	m.pendingOSC52 = text
	m.dirty = true // the host gets its copy with the next frame, even on an idle screen
	if m.copyToClipboard != nil {
		m.copyToClipboard(text)
	}
}
