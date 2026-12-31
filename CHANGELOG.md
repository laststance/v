# Changelog

## [0.6.0] - 2026-12-31

### Added

- Turn the wheel over a shell pane, or press Ctrl+G then the Up arrow, to read output that scrolled off. Each pane keeps at least its last 1,000 rows, and the view stays on its rows when the pane changes size. Typing or Esc goes back to the prompt.
- Programs that follow the mouse pointer, such as Warp Agent CLI, Claude Code, and Emacs menus, light up and pick the row under it.
- The window title and the cursor shape follow the program in the focused pane. In herdr, `HERDR_AGENT=claude v` shows when Claude Code works.
- A new herdr tab opens in the directory of the focused pane.

### Changed

- A line that wraps over several rows copies as one line, so long URLs and commands paste whole. Empty rows below the text are no longer copied.
- `clear` and Ctrl+L remove the text for good. When the pane gets taller again, neither that text nor what scrolled off before it comes back onto the screen.
- Holding the pointer still during a drag copies what is highlighted so far.

### Fixed

- Dragging copies the text even when Terminal.app loses the button release, also inside herdr. In a test in Terminal.app with a busy screen, 4 of 60 drags copied nothing before, and 0 of 120 do now.
- A drag stays on its text while the pane scrolls, for example while Claude Code writes, and goes on when another pane closes.
- A drag that starts on the divider, one cell left of the text, selects from the start of the line.
- Dragging in an unfocused Neovim pane selects from the cell where the button went down.
- Combining marks, joined emoji, and half-width kana such as `ｶﾞ` stay whole on screen and in copies.
- After Ctrl+G, a key that `v` does not use no longer types stray characters into the program.
- The last line of output no longer disappears when a narrow pane gets wide again.
- Ctrl+G then `s` opens the new shell in the current directory with zsh too, and also when that directory was deleted.
- A program that starts after the window changed its colors, such as Neovim, picks the right light or dark theme.
- Rows no longer go blank for a moment while htop or btop redraws.
- The key names after Ctrl+G and messages such as `No room to split` can be read on a light background.

## [0.5.0] - 2026-12-29

### Added

- `v --version`, or `v -v`, prints the version you have installed.

### Changed

- `v --help` starts with the version and the project URL, then lists usage, controls, mouse actions, and options in aligned columns. Titles, keys, and options are bold in a terminal and plain text in a pipe.

## [0.4.0] - 2026-12-29

### Added

- Programs in a pane can copy to the clipboard with OSC 52, for example Vim over SSH. They cannot read the clipboard.
- The bell in any pane reaches the terminal, so Terminal.app can ring or show a badge in the Dock.
- Programs that ask for focus reports now hear when the terminal window gains or loses focus, not only when you switch panes.

### Changed

- Narrowing a pane wraps its text instead of cutting it off. The text comes back when the pane widens again.
- Replaced the deprecated terminal emulator module `charmbracelet/x/vt` with `charm.land/cvt`.

### Fixed

- Programs that ask for the text or background color get the terminal's own colors. Vim and Neovim no longer pick dark colors on a light profile.
- When Terminal.app drops the button release at the end of a drag, the next key, click, or switch to another app copies the text.
- Text with non-ASCII characters copies correctly when no locale is set.

## [0.3.2] - 2026-12-23

### Fixed

- Dragging to copy now works while the program in the pane keeps redrawing, as Claude Code does while it works. The highlight stays until the selected text changes.
- Borders and blocks drawn with the terminal's repeat sequence keep their glyph. Claude Code's `─────` could show as `─nnnn`.
- A drag that starts in a program that reads the mouse stays with that program until you release the button, even outside its pane. A drag that starts on an unfocused pane now reaches the program from its first press.
- The last remaining pane keeps mouse reporting while its program asks for it, so btop and Warp Agent CLI stay clickable.
- While split, the wheel scrolls full-screen programs that do not read the mouse, such as `less`, Vim, and Emacs with default settings.

## [0.3.1] - 2026-12-02

### Fixed

- Dragging across ordinary shell text while split now highlights the selection and copies it on release through the macOS pasteboard and OSC 52; child applications that opt into mouse reporting still receive their drags.

## [0.3.0] - 2026-12-02

### Added

- Click any visible pane while split to move focus directly to that pane (supporting both SGR and X10 terminal mouse reports).
- Mouse reporting automatically enables while two or more panes are visible and disables when returning to a single pane or exiting.
- Forward pane-local mouse and focus events to child applications that opt into terminal mouse or focus reporting.

## [0.2.0] - 2026-11-30

### Changed

- Resting split footer now shows only `Ctrl+G`; the action keys appear after pressing Ctrl+G.
- Terminal autowrap is disabled while `v` owns the alternate screen so full-width rows cannot wrap into duplicated footer lines.

### Added

- Go CI coverage for formatting, vetting, tests, builds, and cross-compilation.
