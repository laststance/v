package main

import (
	"encoding/base64"
	"strings"

	uv "github.com/charmbracelet/ultraviolet"
)

// cellPoint is a 0-based cell position inside one pane.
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
}

// panePoint clamps outer-screen coordinates to the pane's own cell grid.
func panePoint(p *pane, x, y int) cellPoint {
	return cellPoint{
		x: min(max(x-p.offset, 0), p.screen.Width()-1),
		y: min(max(y, 0), p.screen.Height()-1),
	}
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

// selectionText extracts readable text, trimming only the blank padding at each line end.
func selectionText(p *pane, start, end cellPoint) string {
	width := p.screen.Width()
	lines := make([]string, 0, end.y-start.y+1)
	for y := start.y; y <= end.y; y++ {
		from, to := 0, width-1
		if y == start.y {
			from = start.x
		}
		if y == end.y {
			to = end.x
		}
		var text strings.Builder
		for x := 0; x < width; {
			cell := p.screen.CellAt(x, y)
			if cell == nil {
				if x >= from && x <= to {
					text.WriteByte(' ')
				}
				x++
				continue
			}
			// Wide characters occupy placeholder cells after their first cell; copy the
			// grapheme once when any part of its visual span intersects the selection.
			cellWidth := max(1, cell.Width)
			endX := min(width-1, x+cellWidth-1)
			if cell.Width > 0 && x <= to && endX >= from {
				text.WriteString(cell.Content)
			}
			x += cellWidth
		}
		lines = append(lines, strings.TrimRight(text.String(), " "))
	}
	return strings.Join(lines, "\n")
}

// renderPaneWithSelection renders a copied cell grid so highlighting never mutates shell state.
func renderPaneWithSelection(p *pane, sel *selection) string {
	if sel == nil || sel.pane != p || sel.anchor == sel.head {
		return p.screen.Render()
	}
	start, end := sel.ordered()
	lines := make([]string, p.screen.Height())
	for y := range lines {
		row := uv.NewLine(p.screen.Width())
		for x := 0; x < len(row); x++ {
			span := 1
			if cell := p.screen.CellAt(x, y); cell != nil {
				row[x] = *cell
				span = min(max(1, cell.Width), len(row)-x)
			}
			if selectionCoversSpan(start, end, x, y, span) {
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
	point := panePoint(p, x, y)
	m.selection = &selection{pane: p, anchor: point, head: point, active: true}
}

// updateSelection follows drag motion even outside the originating pane by clamping to its edge.
func (m *mux) updateSelection(x, y int) {
	if m.selection == nil || !m.selection.active {
		return
	}
	point := panePoint(m.selection.pane, x, y)
	if point != m.selection.head {
		m.selection.head = point
		start, end := m.selection.ordered()
		m.selection.text = selectionText(m.selection.pane, start, end)
		m.dirty = true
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
	m.copy(selectionText(m.selection.pane, start, end))
}

// finishLostDrag copies a drag that is still open when other input arrives. Terminal.app sometimes
// drops the button release while the screen keeps updating. It copies the text from the last motion,
// because the program may have drawn over the range since. handleInput and handleMouse call it.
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
	m.copy(m.selection.text)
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
	m.pendingOSC52 = text
	m.dirty = true // the host gets its copy with the next frame, even on an idle screen
	if m.copyToClipboard != nil {
		m.copyToClipboard(text)
	}
}
