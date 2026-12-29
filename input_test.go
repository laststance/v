package main

import (
	"bytes"
	"slices"
	"testing"
)

func TestPastingShortcutsDoesNotCloseOrSwitchPanes(t *testing.T) {
	// Arrange
	var d inputDecoder
	var kinds []inputKind
	var received bytes.Buffer
	emit := func(kind inputKind, data []byte) {
		if kind == pasteInput {
			received.Write(data)
		} else {
			kinds = append(kinds, kind)
		}
	}

	// Act: Terminal may split either bracketed-paste marker between reads.
	for _, part := range []string{"\x1b[2", "00~one\n", "\ax\a\x06\a\x02日本語", "\x1b[20", "1~"} {
		d.feed([]byte(part), false, emit)
	}

	// Assert
	if !slices.Equal(kinds, []inputKind{beginPaste, endPaste}) || received.String() != "one\n\ax\a\x06\a\x02日本語" {
		t.Fatalf("paste actions %v, text %q", kinds, received.String())
	}
}

func TestFocusArrowCanArriveInSeparateReads(t *testing.T) {
	// Arrange
	var d inputDecoder
	var actions []inputKind
	emit := func(kind inputKind, _ []byte) { actions = append(actions, kind) }

	// Act
	for _, part := range []string{"\a", "\x1b", "[", "C", "\a\x1bO", "D"} {
		d.feed([]byte(part), false, emit)
	}

	// Assert
	want := []inputKind{commandPrefix, focusRight, commandPrefix, focusLeft}
	if !slices.Equal(actions, want) {
		t.Fatalf("focus actions %v, want %v", actions, want)
	}
}

func TestCtrlGThenCtrlFOrCtrlBFocusesTheAdjacentPane(t *testing.T) {
	// Arrange
	var d inputDecoder
	var actions []inputKind
	emit := func(kind inputKind, _ []byte) { actions = append(actions, kind) }

	// Act
	d.feed([]byte("\a"), false, emit)
	d.feed([]byte("\x06\a\x02"), false, emit)

	// Assert
	want := []inputKind{commandPrefix, focusRight, commandPrefix, focusLeft}
	if !slices.Equal(actions, want) {
		t.Fatalf("focus actions %v, want %v", actions, want)
	}
}

func TestEscapeAndEditingKeysReachTheShellUnchanged(t *testing.T) {
	// Arrange
	var d inputDecoder
	var received bytes.Buffer
	emit := func(kind inputKind, data []byte) {
		if kind == shellInput {
			received.Write(data)
		}
	}

	// Act
	d.feed([]byte("\x1b"), false, emit)
	d.feed(nil, true, emit)
	d.feed([]byte("日本語\x1b[1;5D\x03\x06\x02\a\a"), false, emit)

	// Assert
	if received.String() != "\x1b日本語\x1b[1;5D\x03\x06\x02\a" {
		t.Fatalf("shell received %q", received.String())
	}
}

func TestSGRMouseClickCanArriveInSeparateReads(t *testing.T) {
	// Arrange
	var d inputDecoder
	var kinds []inputKind
	var mouse []string
	var typed bytes.Buffer
	emit := func(kind inputKind, data []byte) {
		kinds = append(kinds, kind)
		switch kind {
		case mouseInput:
			mouse = append(mouse, string(data))
		case shellInput:
			typed.Write(data)
		}
	}

	// Act: split an SGR press across reads, then mix typing with another click in one chunk.
	for _, part := range []string{"\x1b", "[<", "0;42", ";7M", "\x1b[<0;42;7m", "hi\x1b[<0;12;3Mbye"} {
		d.feed([]byte(part), false, emit)
	}

	// Assert
	wantKinds := []inputKind{mouseInput, mouseInput, shellInput, mouseInput, shellInput}
	wantMouse := []string{"\x1b[<0;42;7M", "\x1b[<0;42;7m", "\x1b[<0;12;3M"}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("actions %v, want %v", kinds, wantKinds)
	}
	if !slices.Equal(mouse, wantMouse) {
		t.Fatalf("mouse sequences %q, want %q", mouse, wantMouse)
	}
	if typed.String() != "hibye" {
		t.Fatalf("typed text %q, want %q", typed.String(), "hibye")
	}
}

func TestX10MouseReportIsDecodedAcrossReads(t *testing.T) {
	// Arrange
	var d inputDecoder
	var events []mouseEvent
	emit := func(kind inputKind, data []byte) {
		if kind != mouseInput {
			t.Fatalf("unexpected input kind %v (%q)", kind, data)
		}
		ev, _, status := parseMouse(data)
		if status != mouseComplete {
			t.Fatalf("expected complete mouse event from %q, got status %v", data, status)
		}
		events = append(events, ev)
	}
	press := []byte{'\x1b', '[', 'M', 32 + 0, 32 + 10, 32 + 5}
	release := []byte{'\x1b', '[', 'M', 32 + 3, 32 + 10, 32 + 5}

	// Act
	d.feed(press[:3], false, emit)
	d.feed(press[3:5], false, emit)
	d.feed(append(press[5:], release...), false, emit)

	// Assert
	want := []mouseEvent{
		{button: 0, x: 9, y: 4, release: false},
		{button: 3, x: 9, y: 4, release: true},
	}
	if !slices.Equal(events, want) {
		t.Fatalf("decoded events %+v, want %+v", events, want)
	}
}

func TestClickingWhileAwaitingCtrlGCancelsCommandBeforeMouseEvent(t *testing.T) {
	// Arrange
	var d inputDecoder
	var kinds []inputKind
	emit := func(kind inputKind, _ []byte) { kinds = append(kinds, kind) }

	// Act: a press cancels Ctrl+G; wheel and release leave a pending Ctrl+G intact.
	d.feed([]byte("\a\x1b[<0;45;3M"), false, emit)
	d.feed([]byte("\a\x1b[<64;45;3M\x1b[<0;45;3ms"), false, emit)

	// Assert
	want := []inputKind{
		commandPrefix, cancelCommand, mouseInput,
		commandPrefix, mouseInput, mouseInput, splitPane,
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("actions %v, want %v", kinds, want)
	}
}

func TestPastingSGRMouseSequenceReachesShellAsLiteralText(t *testing.T) {
	// Arrange
	var d inputDecoder
	var kinds []inputKind
	var pasted bytes.Buffer
	emit := func(kind inputKind, data []byte) {
		if kind == pasteInput {
			pasted.Write(data)
		} else {
			kinds = append(kinds, kind)
		}
	}

	// Act
	d.feed([]byte("\x1b[200~\x1b[<0;12;3M\x1b[201~"), false, emit)

	// Assert
	if !slices.Equal(kinds, []inputKind{beginPaste, endPaste}) || pasted.String() != "\x1b[<0;12;3M" {
		t.Fatalf("paste actions %v, text %q", kinds, pasted.String())
	}
}

func TestHostReportsNeverReachTheShellAsTyping(t *testing.T) {
	cases := []struct {
		name  string
		reads []string
		want  []inputKind
	}{
		{name: "window focus", reads: []string{"\x1b[O\x1b[I"}, want: []inputKind{windowBlurred, windowFocused}},
		{name: "window focus split across reads", reads: []string{"\x1b", "[", "O"}, want: []inputKind{windowBlurred}},
		{name: "color reply ending in BEL, which is also Ctrl+G", reads: []string{"\x1b]11;rgb:ffff/ffff/ffff\a"}, want: []inputKind{hostColor}},
		{name: "color reply ending in ST", reads: []string{"\x1b]10;rgb:0000/0000/0000\x1b\\"}, want: []inputKind{hostColor}},
		{name: "color reply split across reads", reads: []string{"\x1b]", "11;rgb:ff", "ff/ffff/ffff\x1b", "\\"}, want: []inputKind{hostColor}},
		{name: "reports between Ctrl+G and its key", reads: []string{"\a", "\x1b[O\x1b[I\x1b]11;rgb:0/0/0\a", "s"}, want: []inputKind{commandPrefix, windowBlurred, windowFocused, hostColor, splitPane}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var d inputDecoder
			var kinds []inputKind

			// Act
			for _, read := range tc.reads {
				d.feed([]byte(read), false, func(kind inputKind, _ []byte) { kinds = append(kinds, kind) })
			}

			// Assert
			if !slices.Equal(kinds, tc.want) {
				t.Errorf("actions %v, want %v", kinds, tc.want)
			}
		})
	}
}

func TestInputThatLooksLikeAHostReportReachesTheShell(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "Alt+]", input: "\x1b]", want: "\x1b]"},
		{name: "Alt+] and then 1", input: "\x1b]1", want: "\x1b]1"},
		{name: "Alt+] and then text", input: "\x1b]11;echo", want: "\x1b]11;echo"},
		{name: "pasted reports", input: "\x1b[200~\x1b[I\x1b]11;rgb:0/0/0\a\x1b[201~", want: "\x1b[I\x1b]11;rgb:0/0/0\a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var d inputDecoder
			var typed bytes.Buffer
			emit := func(kind inputKind, data []byte) {
				if kind == shellInput || kind == pasteInput {
					typed.Write(data)
				}
			}

			// Act: the second call is the Escape timeout.
			d.feed([]byte(tc.input), false, emit)
			d.feed(nil, true, emit)

			// Assert
			if typed.String() != tc.want {
				t.Errorf("shell received %q, want %q", typed.String(), tc.want)
			}
		})
	}
}

func TestColorReplyThatStallsHalfwayNeverActsAsCtrlG(t *testing.T) {
	// Arrange
	var d inputDecoder
	var kinds []inputKind
	emit := func(kind inputKind, _ []byte) { kinds = append(kinds, kind) }

	// Act: the Escape timeout fires before the reply's final BEL; then the user types x.
	d.feed([]byte("\x1b]11;rgb:ffff/ffff/ffff"), false, emit)
	d.feed(nil, true, emit)
	d.feed([]byte("\ax"), false, emit)

	// Assert
	if want := []inputKind{hostColor, shellInput}; !slices.Equal(kinds, want) {
		t.Errorf("actions %v, want %v without closing a pane", kinds, want)
	}
}

func TestKeyThatCtrlGDoesNotKnowIsDroppedWhole(t *testing.T) {
	cases := []struct{ name, key string }{
		{"Page Down", "\x1b[6~"},
		{"F5", "\x1b[15~"},
		{"F1", "\x1bOP"},
		{"Option+Left as CSI", "\x1b[1;3D"},
		{"Option+Left as Escape b", "\x1bb"},
		{"Option+Up with a Meta prefix", "\x1b\x1b[A"},
		{"Option+Return", "\x1b\r"},
		{"text from an input method", "日本"},
		{"plain letter", "q"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for cut := range len(tc.key) {
				// Arrange
				var d inputDecoder
				var actions []inputKind
				typed := ""
				emit := func(kind inputKind, data []byte) {
					actions = append(actions, kind)
					if kind == shellInput {
						typed += string(data)
					}
				}
				first, second := tc.key[:cut], tc.key[cut:]
				if tc.name == "text from an input method" && cut == 3 {
					continue // Two whole characters in two reads are two keys.
				}

				// Act: the key may arrive in two reads. A normal key follows.
				d.feed([]byte("\a"+first), false, emit)
				d.feed([]byte(second), false, emit)
				d.feed([]byte("z"), false, emit)

				// Assert
				if want := []inputKind{commandPrefix, cancelCommand, shellInput}; !slices.Equal(actions, want) || typed != "z" {
					t.Errorf("cut after %d bytes: actions %v typed %q, want %v and only %q", cut, actions, typed, want, "z")
				}
			}
		})
	}
}

func TestEscapeAfterCtrlGCancelsAfterTheTimeout(t *testing.T) {
	// Arrange
	var d inputDecoder
	var actions []inputKind
	emit := func(kind inputKind, _ []byte) { actions = append(actions, kind) }

	// Act
	d.feed([]byte("\a\x1b"), false, emit)
	d.feed(nil, true, emit)

	// Assert
	if want := []inputKind{commandPrefix, cancelCommand}; !slices.Equal(actions, want) {
		t.Errorf("actions %v, want %v", actions, want)
	}
}
