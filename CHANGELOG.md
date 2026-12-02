# Changelog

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
