package main

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

const (
	prefixKey       = '\a' // Ctrl+G
	pasteStart      = "\x1b[200~"
	pasteEnd        = "\x1b[201~"
	mouseButtonMask = 0b0000_0011
	mouseMotionBit  = 0b0010_0000
	mouseWheelBit   = 0b0100_0000
	mouseExtraBit   = 0b1000_0000
)

type inputKind uint8

const (
	shellInput inputKind = iota
	commandPrefix
	cancelCommand
	focusLeft
	focusRight
	splitPane
	closePane
	narrowPane
	widenPane
	scrollUp
	scrollDown
	beginPaste
	pasteInput
	endPaste
	mouseInput
	windowFocused
	windowBlurred
	hostColor
)

// mouseEvent describes one terminal mouse report in 0-based outer-screen coordinates.
type mouseEvent struct {
	button  byte
	x       int
	y       int
	release bool
}

// isMotion reports a pointer-movement event rather than a click or wheel tick.
func (e mouseEvent) isMotion() bool { return e.button&mouseMotionBit != 0 }

// isWheel reports a scroll-wheel event.
func (e mouseEvent) isWheel() bool { return e.button&mouseWheelBit != 0 }

// isPress reports a button press (not a release, drag/hover motion, or wheel tick).
func (e mouseEvent) isPress() bool {
	return !e.release && !e.isMotion() && !e.isWheel() && (e.button&mouseButtonMask != 3 || e.button&mouseExtraBit != 0)
}

// isPrimary reports a press, drag, or release of the left button.
func (e mouseEvent) isPrimary() bool {
	button := e.button & mouseButtonMask
	// An X10 release does not say which button came up.
	return e.button&(mouseWheelBit|mouseExtraBit) == 0 && (button == 0 || e.release && button == 3)
}

// isPrimaryPress reports a left-button press that selects the clicked pane.
func (e mouseEvent) isPrimaryPress() bool { return e.isPrimary() && !e.release && !e.isMotion() }

// isHover reports pointer movement while no button is down.
func (e mouseEvent) isHover() bool {
	return !e.release && e.isMotion() && e.button&(mouseWheelBit|mouseExtraBit) == 0 && e.button&mouseButtonMask == 3
}

type mouseParseStatus uint8

const (
	mouseInvalid mouseParseStatus = iota
	mouseIncomplete
	mouseComplete
)

// parseMouse decodes one SGR (\x1b[<Pb;Px;PyM/m) or legacy X10 (\x1b[MCbCxCy) mouse report.
func parseMouse(b []byte) (mouseEvent, int, mouseParseStatus) {
	if len(b) < 3 || b[0] != 0x1b || b[1] != '[' {
		return mouseEvent{}, 0, mouseInvalid
	}
	switch b[2] {
	case '<':
		var vals [3]int
		field, digits := 0, 0
		for i := 3; i < len(b); i++ {
			c := b[i]
			switch {
			case c >= '0' && c <= '9':
				digits++
				if digits > 6 {
					return mouseEvent{}, 0, mouseInvalid
				}
				vals[field] = vals[field]*10 + int(c-'0')
			case c == ';' && digits > 0 && field < 2:
				field++
				digits = 0
			case (c == 'M' || c == 'm') && field == 2 && digits > 0:
				if vals[0] > 255 {
					return mouseEvent{}, 0, mouseInvalid
				}
				return mouseEvent{
					button:  byte(vals[0]),
					x:       vals[1] - 1,
					y:       vals[2] - 1,
					release: c == 'm',
				}, i + 1, mouseComplete
			default:
				return mouseEvent{}, 0, mouseInvalid
			}
		}
		return mouseEvent{}, 0, mouseIncomplete
	case 'M':
		if len(b) < 6 {
			return mouseEvent{}, 0, mouseIncomplete
		}
		if b[3] < 32 || b[4] < 32 || b[5] < 32 {
			return mouseEvent{}, 0, mouseInvalid
		}
		cb := b[3] - 32
		release := cb&(mouseMotionBit|mouseWheelBit|mouseExtraBit) == 0 && cb&mouseButtonMask == 3
		return mouseEvent{
			button:  cb,
			x:       int(b[4]) - 33,
			y:       int(b[5]) - 33,
			release: release,
		}, 6, mouseComplete
	default:
		return mouseEvent{}, 0, mouseInvalid
	}
}

// colorReplyLength measures a host color reply (OSC 10 or 11) at the start of b, such as
// "\x1b]11;rgb:ffff/ffff/ffff\a". It returns 0 when b holds none, and more when b is the start of one.
func colorReplyLength(b []byte) (n int, more bool) {
	const intro = "\x1b]1"
	for i, c := range b {
		switch {
		case i < len(intro):
			if c != intro[i] {
				return 0, false
			}
		case i == len(intro):
			if c != '0' && c != '1' {
				return 0, false
			}
		case i == len(intro)+1:
			if c != ';' {
				return 0, false
			}
		case c == '\a', c == '\\' && b[i-1] == 0x1b:
			return i + 1, false
		case b[i-1] == 0x1b, c != 0x1b && strings.IndexByte("rgba:/#0123456789ABCDEFcdef", c) < 0:
			return 0, false
		}
	}
	return 0, true
}

// keyLength measures the one key at the start of b, so that Ctrl+G plus a key takes or drops that key
// whole. It returns 0 when b may end in the middle of a key. feed calls it after Ctrl+G.
func keyLength(b []byte) int {
	if b[0] >= utf8.RuneSelf {
		// An input method sends all its text at once, so take the whole run.
		n := 0
		for n < len(b) && b[n] >= utf8.RuneSelf {
			if !utf8.FullRune(b[n:]) {
				return 0
			}
			_, size := utf8.DecodeRune(b[n:])
			n += size
		}
		return n
	}
	if b[0] != 0x1b {
		return 1
	}
	switch {
	case len(b) == 1:
		return 0
	case b[1] == '[':
		// Parameters such as "1;3" come before the final byte.
		for i := 2; i < len(b); i++ {
			if b[i] < 0x20 || b[i] > 0x3f {
				return i + 1
			}
		}
		return 0
	case b[1] == 'O':
		if len(b) < 3 {
			return 0
		}
		return 3
	}
	// Option (Meta) sends Escape in front of the key.
	if n := keyLength(b[1:]); n > 0 {
		return 1 + n
	}
	return 0
}

// commandFor returns what a key does after Ctrl+G. feed calls it with exactly one key.
func commandFor(key []byte) inputKind {
	switch string(key) {
	// Both normal and application-cursor mode encode arrows on macOS.
	case "\x1b[D", "\x1bOD", "\x02": // Left, Ctrl+B
		return focusLeft
	case "\x1b[C", "\x1bOC", "\x06": // Right, Ctrl+F
		return focusRight
	case "\x1b[A", "\x1bOA":
		return scrollUp
	case "\x1b[B", "\x1bOB":
		return scrollDown
	case "s":
		return splitPane
	case "x":
		return closePane
	case "-":
		return narrowPane
	case "+":
		return widenPane
	}
	return cancelCommand
}

// inputDecoder recognizes v's controls while preserving the shell's other input bytes.
// A partial arrow or paste delimiter may span multiple reads from Terminal.app.
type inputDecoder struct {
	pending []byte
	command bool
	pasting bool
}

// feed delivers complete actions in order. expired flushes a lone Escape to its shell.
func (d *inputDecoder) feed(data []byte, expired bool, emit func(inputKind, []byte)) {
	d.pending = append(d.pending, data...)
	for len(d.pending) > 0 {
		b := d.pending
		marker, payload := pasteStart, shellInput
		if d.pasting {
			marker, payload = pasteEnd, pasteInput
		}
		// Consume paste markers before interpreting any command-prefix bytes.
		if bytes.HasPrefix(b, []byte(marker)) {
			if d.pasting {
				emit(endPaste, nil)
			} else {
				emit(beginPaste, nil)
			}
			d.pasting, d.command = !d.pasting, false
			d.pending = b[len(marker):]
			continue
		}
		if !expired && bytes.HasPrefix([]byte(marker), b) {
			return
		}
		if !d.pasting {
			ev, width, status := parseMouse(b)
			if status == mouseIncomplete && !expired {
				return
			}
			if status == mouseComplete {
				// Pressing a mouse button cancels a pending Ctrl+G prefix before handling the click.
				if d.command && ev.isPress() {
					d.command = false
					emit(cancelCommand, nil)
				}
				emit(mouseInput, b[:width])
				d.pending = b[width:]
				continue
			}
			// These come from the host terminal, not the keyboard, so a pending Ctrl+G stays pending.
			if bytes.HasPrefix(b, []byte(ansi.Focus)) || bytes.HasPrefix(b, []byte(ansi.Blur)) {
				kind := windowFocused
				if bytes.HasPrefix(b, []byte(ansi.Blur)) {
					kind = windowBlurred
				}
				emit(kind, nil)
				d.pending = b[len(ansi.Focus):]
				continue
			}
			length, more := colorReplyLength(b)
			// A reply can stall halfway, for example over SSH. It ends in BEL, the same byte as Ctrl+G,
			// so once it is clearly a reply, wait for that end past the Escape timeout too.
			if more && (!expired || len(b) >= len("\x1b]11;")) {
				return
			}
			if length > 0 {
				emit(hostColor, b[:length])
				d.pending = b[length:]
				continue
			}
		}

		n := 1
		switch {
		case d.command && !d.pasting:
			n = keyLength(b)
			if n == 0 && !expired {
				return
			}
			if n == 0 {
				n = len(b)
			}
			emit(commandFor(b[:n]), nil)
			if b[0] == prefixKey {
				emit(shellInput, b[:1])
			}
			d.command = false
		case !d.pasting && b[0] == prefixKey:
			d.command = true
			emit(commandPrefix, nil)
		default:
			// Forward ordinary input in runs, including UTF-8 and unrecognized escape sequences.
			n = len(b)
			special := "\x1b\a"
			if d.pasting {
				special = "\x1b"
			}
			if next := bytes.IndexAny(b[1:], special); next >= 0 {
				n = next + 1
			}
			emit(payload, b[:n])
		}
		d.pending = b[n:]
	}
}
