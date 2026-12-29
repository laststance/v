<p align="center">
  <img src=".github/assets/v.jpg" alt="v logo" width="400">
</p>

<h1 align="center">for Terminal.app</h1>

**Terminal.app cannot open two shells side by side in one tab. `v` can.** Terminal.app's own **Split Pane** (⌘D) only shows the same session twice, one above the other.

Run `v` at a shell prompt to open two independent shells side by side in the current terminal tab. Both start in the current directory using `$SHELL`. Closing the last pane returns to the original prompt.

<p align="center">
  <img src=".github/assets/v-demo.gif" alt="v in Terminal.app: Claude Code writes main.go in the left pane while Neovim shows the file in the right pane" width="830">
</p>

## Install

With Go 1.26 or later, run:

```sh
go install laststance.io/v@latest
```

Run `v` from the directory you want both shells to open in. If your shell cannot find `v`, add Go's binary directory to your `PATH` (`$GOBIN`, or `$(go env GOPATH)/bin` by default).

Run `v --version` (or `v -v`) to see which version you have, and `v --help` (or `v -h`) for the controls.

## Controls

While the terminal is split, click any pane to focus it, or press **Ctrl+G**, release it, then press one key. The bottom-left corner shows only `Ctrl+G` until you press it, then lists the keys you can press next. When one pane remains, its shell uses the full height. Press **Ctrl+G**, then `s`, to split it again.

| Key | Action |
| --- | --- |
| Left arrow or Ctrl+B | Focus the pane on the left |
| Right arrow or Ctrl+F | Focus the pane on the right |
| `s` | Open a new shell to the right of the focused pane, in the same directory |
| `-` or `+` | Narrow or widen the focused pane by up to four columns |
| `x` | Close the focused pane and hang up its running job |
| Up or Down arrow | Page back and forth through the output that scrolled off the focused pane |
| Ctrl+G | Send a literal Ctrl+G to the focused shell |
| Esc | Cancel without doing anything |

Typing `exit` in a shell also closes its pane. Other panes keep running.

In Terminal.app, use **⌘V** to paste into the focused shell. While split, click any pane to focus it; drag across text to select it, and releasing the mouse copies the selection automatically. Holding the pointer still during a drag already copies what is highlighted so far. A line that wraps over several rows copies as one line. Hold **Fn** while dragging only when you want Terminal.app's native selection instead (**Fn+Option** for a rectangular selection, then **⌘C**). When one pane remains, mouse reporting turns off so normal dragging selects text, unless the program in it asks for the mouse.

While split, turn the wheel over a shell to read output that scrolled off. A mark such as `[36/92]` in the pane's top-right corner shows how many rows up you are, and how many the pane keeps. It keeps at least the last 1,000. Typing, or pressing **Esc**, goes back to the prompt. With one pane left, use **Ctrl+G**, then the Up arrow. A screen that you clear with `clear` or Ctrl+L is not kept.

Programs that read the mouse, such as btop, get the clicks, drags, wheel, and pointer movement over their pane. Clicking an unfocused pane only focuses it. In a full-screen program that does not read the mouse, such as `less`, the wheel sends arrow keys.

Programs in a pane can also:

- copy to the clipboard with OSC 52, for example Vim over SSH. They cannot read the clipboard.
- ring the terminal bell.
- hear when the Terminal.app window gains or loses focus.
- read the window's text and background colors, to pick a light or dark theme.
- set the window title and the cursor shape while their pane has the focus.

Inside [herdr](https://herdr.dev), a new herdr tab opens in the directory of the focused pane. herdr looks only at the program in front, which is `v`, so it does not list an agent such as Claude Code by itself. Start `v` with `HERDR_AGENT=claude v` to see when Claude Code works or waits.

## Build

From this directory on macOS, run `go build -o v .`, then `./v`.
