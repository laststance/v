# Changelog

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
