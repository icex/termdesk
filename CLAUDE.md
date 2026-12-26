# Termdesk Development Notes

Internal notes for people hacking on termdesk. Mostly gotchas I want future-me
to remember, plus a rough map of the codebase.

## Build

```bash
go build -o bin/termdesk ./cmd/termdesk
./bin/termdesk

# Tests
go test ./...

# Race detector
go test ./... -race

# Android / Termux — must build, not `go run`
GOOS=android go build -o bin/termdesk ./cmd/termdesk

# Performance overlay (FPS/timing + ~/.local/share/termdesk/perf.log)
TERMDESK_PERF=1 ./bin/termdesk
```

## Dependencies

- Go 1.26+
- `charm.land/bubbletea/v2`
- `charm.land/cvt` — VT emulator (successor of `charmbracelet/x/vt`)
- `github.com/creack/pty` — PTY
- `charm.land/lipgloss/v2` — styling
- `github.com/charmbracelet/harmonica` — spring physics

## Layout

```
cmd/termdesk/       entry point, CLI, session bootstrap
internal/
  app/              root Model, Update, View, rendering, animations
  config/           TOML config, themes, keybindings, project config
  workspace/        workspace save/restore
  window/           window state, manager, hit testing, drag, tiling, splits
  terminal/         PTY, VT bridge, input/mouse, image passthrough
  menubar/          top menu bar + widgets
  dock/             bottom dock (shortcuts + window list)
  launcher/         command palette
  clipboard/        clipboard ring buffer + history overlay
  notification/     toasts + notification center
  session/          dtach-style client/server over Unix sockets
  settings/         settings panel
  widget/           built-in + custom widgets
  appmanifest/      TOML app manifests + registry
  contextmenu/      right-click menus
  tour/             first-launch tour
  ttyprobe/         asks the terminal what it can do, keeps what is typed meanwhile
  textwidth/        splits, measures and cuts text in screen columns
  tomlval/          reads and writes values of hand-written TOML files
  vtfix/            corrections to the VT emulator
  vtstate/          reads the state of the VT emulator and rebuilds it
  handover/         what a restart in place passes to the next build, and the exec
  apps/registry/    app registry used by dock/launcher/menubar
pkg/
  geometry/         Rect / Point
  ringbuf/          generic ring buffer
apps/
  calc/ minesweeper/ snake/ solitaire/ blockdrop/
```

## Bubble Tea v2 notes

- `View()` returns `tea.View` (a struct), not `string` — use `tea.NewView(s)` or `v.SetContent(s)`.
- `tea.KeyPressMsg` is `type KeyPressMsg Key`; build with `tea.Key{Code: 'q'}`.
- No `tea.WithAltScreen()` / `tea.WithMouseAllMotion()` — these are fields on `tea.View`.
- Mouse modes: `MouseModeNone`, `MouseModeCellMotion`, `MouseModeAllMotion`.
- Force TrueColor with `tea.WithColorProfile(colorprofile.TrueColor)`.
- Don't set `v.BackgroundColor` / `v.ForegroundColor` — they emit sticky OSC 10/11.

## State

- `Update()` returns a `tea.Model` value — pointer fields (`*renderCache`, `*programRef`)
  are shared across copies, plain fields are not.
- Don't mutate model state in `View()` — causes corruption.
- `bufio.Writer` is not safe for concurrent writes; protect with a mutex.
- What a terminal reports to the app (output, bell, images, …) goes through
  `terminalNews.add()`, which sends one message per frame. With a `p.Send` for each report,
  a key waited for seconds behind the output of a few windows. Such a message must be
  comparable, and mean the same if it comes only once.

## Rendering pipeline

1. Composite windows into a cell `Buffer` (painter's algorithm).
2. `BufferToString()` emits ANSI — pre-size the builder (`sb.Grow(width*height*50)`).
3. Wrap in `StyledString` for `tea.View.SetContent()`.
4. `stampANSI()` parses lipgloss output back into the cell buffer. It reads text and
   SGR only: titles and copied text end up in there, so never feed it to an emulator.

Draw text with `Buffer.SetText()` and measure or cut it with `internal/textwidth`,
which counts columns like the emulator, Bubble Tea and Lip Gloss do. Counting runes,
or a library with other tables, displaces the rest of the row for emoji, Chinese,
Hindi or Thai. The second column of a wide character is a cell with `Width` 0.

Everything that `View()` calls must cope with a screen of one cell
(`TestTinyScreens`): a panic there ends the session with all its programs.

## Input modes

- **Normal** — window-management keys (h/j/k/l, n, w, …).
- **Terminal** — everything goes to the PTY; prefix key (default `Ctrl+A`) gates WM actions.
- **Copy** — vim-style scrollback. Uses a frozen snapshot while active (tmux-like).
  The snapshot belongs to one terminal: when the focus moves to another one, or the
  terminal goes away, `syncCopyMode()` leaves copy mode and restores the mode it
  was started in.
- `default_terminal_mode` (default on): spawning or focusing a window enters
  Terminal. Focus paths call `syncFocusInputMode()` (restore, workspace switch,
  number keys, quick switch, click, Exposé pick, minimize/close auto-focus),
  which also drops Terminal when nothing is left to type into. Tab / next-window
  stepping deliberately keeps the current mode so Normal-mode cycling still works.

### Keys, mouse and overlays

- `sendKey()` is the only path for keys from the user to a program (windows, panes,
  quake, synchronized panes). Text sent with `Terminal.SendText` keeps its order.
- The app reads its input through `session.Input`. Its `pasteFilter` takes out the texts of
  pastes, and of the clipboard if the terminal answers with it (OSC 52), and gives the
  decoder of Bubble Tea a private character for each. The filter in `inputOptions()` puts
  the text back into the message. The decoder would read a paste like typed input: it drops
  sequences, and an unfinished one (`ESC ]0;`) takes the end mark and everything typed later
  along. And if an answer pauses for 50 ms, it takes the rest for keys.
- `Input.Read` reads the terminal once and may keep back nothing but such a text: Bubble Tea
  waits for the descriptor before each read, so the rest would only come with the next key.
- The rest of a start mark completes it, however late it comes, if it comes in one piece.
  The program has got `ESC` or `ESC [` as keys then, so the rest is typed behind them: a
  shell runs the lines of a paste without its mark. Behind more than that it is dropped.
- iTerm2 sends mouse and focus reports within a long paste: `dropReport()` takes them out.
  An answer ends at a character that it cannot contain, or when nothing comes for 5 s
  (`answerTimeout`). Until then `ClipboardTimeoutMsg.Arriving` makes the model wait.
- A shell without its first prompt runs the lines of a paste. So a paste with line breaks
  waits in `Model.typedEarly` until the program has asked for marks around pastes or is 2 s
  old (`Terminal.Starting()`), and so do all keys and mouse events after it. Every paste into
  a program goes through `Model.pasteText()`, which sees to that. If the program ends
  meanwhile, what waits takes effect before its `PtyClosedMsg`, or another one would get it.
- Pasted text can contain anything. `Terminal.Paste` removes every ESC, with bracketed
  paste and without. Whatever shows such a text needs `oneLine()` or the like.
- `Terminal.Paste` writes to the queue directly and first waits until the keys before it
  are through `inputForwardLoop`. Anything else that must stay behind keys needs
  `SendText` or the same wait.
- The terminal whose program got a mouse press gets the whole drag and the release,
  wherever the pointer is by then. Shift + drag selects text instead.
- While `hasActiveOverlay()` is true nothing below an overlay sees the mouse. The
  wheel moves its selection. A new overlay belongs into that function and into the
  `overlays` map of the tests.
- Take the places for drawing and for clicking from the same function, like `toastBoxes()`
  and `workspacePickerPage()`.

## Sessions

- dtach-style client/server over Unix sockets.
- TLV framing: `I` input, `O` output, `R` resize, `D` detach, `S` redraw. Restarts:
  `U` go on as another build, `H` hello of the app, `Y` ready for the end of the input,
  `E` result, `P` the client goes on with a paste.
- Requests to a running session go to its control socket `<session>.ctl`. A connection
  to the main socket takes the place of the attached client.
- Detach via prefix+d → server writes OSC `\x1b]666;detach\x07`.
- Don't strip `SSH_TTY` — BT v2 sync output (mode 2026) needs it to wrap through the PTY proxy.
- Liveness checks inspect PID/socket metadata and never attach. PIDs get reused,
  so the process must also have been started with `--server NAME`; when its
  arguments cannot be read, the session counts as alive. Capability probes
  use poll with bounded timeouts, including inherited blocking TTYs.
- Client picks one of two read loops at attach time based on a DECRQM probe
  (`probeSync2026()`):
  - Mode-2026 terminals (iTerm2, kitty, WezTerm): `clientReadLoopSync` — 8ms tick,
    passes the frames on with their sync markers.
  - Everyone else (Termux, plain xterm, …): `clientReadLoopBasic` — rate-limited
    using the sync markers as frame boundaries, 30ms min interval (~33fps cap).
- Server injects a DECRQM reply after child start so BT enables sync wrapping
  even when `SSH_TTY` is set.
- Every question to the terminal goes through `ttyprobe.Ask`. It cuts the answer out of
  the input and keeps the rest, which `clientWriteLoop` sends first. The pattern must
  match the whole answer and, if possible, nothing that a key sends. Late answers are
  dropped for 5 s after the last question: `ESC[1;2R` is a cursor position and Shift+F3.
- What the user types after starting termdesk is for the session. So `Attach(name, start)`
  makes the terminal raw and switches on the marks of pastes first, then starts the server
  (`start`), connects, and asks the terminal. An error must undo both and drop the rest of a
  paste. Bubble Tea looks at the size before it listens for changes, and the client may
  attach in between: `repeatFirstResize()` makes it look again.
- The server sets the input side of the app's PTY raw before the app starts, or a Ctrl+C
  typed early would end the app. The output side stays cooked, for crash reports.
- What is typed after a detach, or after the end of the session, belongs to the shell. So
  the client also watches the connection while it waits for input, and does not read on once
  it is closed. It ends the write loop first, then the connection and the read loop, and
  resets the terminal. It only reads and drops the rest of a paste or clipboard answer that
  the session has got in part (`dropRest`, until nothing comes for 2 s): the shell would run
  its lines. For that, `clientWriteLoop` tracks input before it sends it.
- Output that is left when the server has closed the connection is dropped (`sessionOutput`):
  on a slow terminal the shell would wait for it. But the read loop goes on to its end,
  because the server may have sent `MsgRestart` before.
- A client may take nothing for `clientTimeout` before it is detached. On a slow connection
  the output that it has got already takes seconds.
- Detach in the menu waits for the release of the button (`detachOnRelease`), or the shell
  gets its report.
- `endInput()` ends a paste for the app if the client is gone, or it would never end. One that
  goes on after a restart in place says so with its first message (`P`): any other first
  message ends the paste, too. A clipboard answer does not go on: the server cancels it
  (`cancelAnswer()`), and the client drops the rest.
- `stillRuns()` is only for the last message of the client. A killed server leaves its files
  behind for a moment, and looks like one that is just executing another build: a zombie, or
  without arguments. So neither is a reason to remove the files.
- `Attach()` records the client's `WAYLAND_DISPLAY`/`DISPLAY`/`XAUTHORITY` in
  `<session>.env` next to the socket, and `buildChildEnv()` applies it to new
  panes. Without it a session created over SSH has no display, so Ctrl+V in Claude
  Code / Codex (they read the clipboard themselves) fails from a local terminal.
  Processes already running keep their old environment.
- Reattach repaints via SIGWINCH → `WindowSizeMsg` → renderer erase. Needs
  bubbletea ≥ v2.0.9: older renderers skipped the flush when the view and size
  were unchanged, leaving a blank screen until the next keypress.

## Restart in place

`termdesk restart [NAME]` and the File menu make another build go on with a session.
The app, the client and the server each `exec` it in their own process, so programs
keep their PID, parent and PTY. State goes through a private file, descriptors are
inherited.

- Order: the server lets the new build check its own state (`--check-handover`), then
  asks the app, which pauses all terminals, saves its state, has it checked and execs
  (`Model.restart`, `execApp`). Then the client, then the server
  (`session/server_restart.go`). Until its exec each process goes on if something fails.
  After the exec nothing can bring programs back, so whatever can fail belongs into the
  check.
- What the user types or pastes meanwhile must arrive once, whole and with the same
  meaning: a paste that is cut turns into typed Enters. So the server holds the input
  (`holdInput`), but never within a key or a paste, and refuses if a paste does not end.
  Bubble Tea reads ahead: the restart begins only when the app gets the report of the
  mode `session.InputEnd`, which the server writes behind the last input
  (`restarts.filter`). `inputStream` uses the paste filter and the decoder of the app, to
  agree with it on where a key or a paste ends: ask `inPaste()` and `torn()`.
- The client leaves between two keys and gives its successor the terminal as it is: raw,
  in the modes of the app. Don't reset or probe the terminal in between, bracketed paste
  must stay on. `termModes.replay()` therefore also sends what the app has switched off.
  If it leaves within a paste, it says so in `handover.Client.Pasting`.
- What is not in `handover.App` or `handover.Terminal` is lost in a restart. New state of
  a model or a terminal that must survive needs a field there, in the capture and in the
  restore. Fields of `window.Window` come along by themselves.
- `handover.App.Dock` is only for builds that do not know `Window.Order`. It can go with
  the next bump of `handover.Version`.
- The check runs `New()`, `NewResumed()` and `View()` while the old app still runs.
  Whatever changes files or starts programs belongs into `Init()`, which only Bubble Tea
  calls. `perf.log` is opened there: it goes on after a restart in place, any other start
  begins a new one.
- Bump `handover.Version` when the format changes: a field gets another name or meaning,
  or its zero value would be misread. gob skips fields that one side does not know, so a
  plain new field needs no bump. Builds with different versions refuse each other, and
  the session needs one normal restart.
- `vtstate` and `vtfix/wrap.go` use private fields of `cvt` with reflection. After an
  update of `cvt` run their tests: with other fields every restart is refused, and the
  corrections of the pending wrap are missing.
- Output that arrives meanwhile waits in the PTY. Pausing interrupts reads with a
  deadline, so PTYs must stay non-blocking (`fileutil.Pollable`): never call `Fd()` on
  them, use `SyscallConn()`.
- `handover.Inherit` closes everything that is not listed on exec. Bubble Tea leaves an
  epoll descriptor open otherwise, one more with each restart.
- Children survive the exec, too. End and reap those that the state does not mention,
  as `widget.StopCommands` does, or they stay as zombies.
- The server starts an app with injected DECRQM replies; a resumed app sends them to
  Bubble Tea itself (`runApp`).

## Quake terminal

- Dropdown terminal that slides from the top.
- Default toggle `Ctrl+Backtick` (`quake_terminal` binding).
- Height via `quake_height_percent` (10–90, default 40).
- Single persistent terminal; bottom border is draggable for resize.
- Copy mode works — uses `quakeTermID = "__quake__"` sentinel.
- Regular windows are visually dimmed while the quake is visible.
- Impl: `app_terminal.go` (lifecycle) + `render_quake.go` (rendering).

## Window layout on resize

- Layout state lives on the window: `PreMaxRect` (maximized), `Snap` (left/right/top/bottom
  half), `AutoMaximized`. `ClampAllWindows()` / `window.Fit()` re-derive rects from that
  state on every `WindowSizeMsg`, so maximized and snapped windows follow the host size
  (e.g. phone attaches, then desktop reattaches to the same session).
- Anything that places a window freely (move, resize, tile, cascade, drag) must call
  `unpin()` / clear `Snap`, or the next resize snaps it back.
- Tiles and halves are at least 20 columns wide and as high as title bar, one content row
  and border (`placeTile()`, `Window.minHeight()`). Where they don't fit side by side they
  overlap evenly. `Enlarge()` corrects what older versions have saved without any space.
- `Manager.Windows()` is the z-order, back to front. `Window.ZIndex` is the history of the
  focus (`byUse()`): it decides which window gets the focus after another one is closed or
  minimized, and in quick switching. `FocusWindow()` changes both, a layout only the z-order.
- `TileAll` / `TileColumns` / `TileRows` change the z-order when tiles overlap
  (`stackTiles()`): the focused tile on top, something of each other one visible. They do it
  in the slice they get, so pass `Manager.Windows()` itself, never a copy. In tiling mode
  `Update()` calls `Uncover()` after each change of the focus, which does the same if a tile
  has disappeared.
- Tiles are in the order of the dock (`Window.Order`), and so is Tab. In tiling mode a swap
  exchanges the numbers of both windows, and `PlaceNextTo()` puts a new one beside the
  focused one: a change of the rects alone would be gone with the next layout. Cascade goes
  by the z-order, or the windows would cover each other's title bars.
- Windows of a fixed size (games) shrink with the screen. `FullWidth` and `FullHeight` keep
  the size that they get back.
- Compact mode (`Manager.Compact()`, screen < 80×20): every resizable window is
  auto-maximized; leaving compact restores them. Maximize on an auto-maximized window
  promotes it to a real maximize so it stays full-size on the bigger screen.
- Drag motion at the click position is ignored — touch taps send it, and it used to
  un-maximize the window.
- `WindowSizeMsg` never lays out for less than 20×5; a smaller terminal shows the top
  left part. Rendering code can rely on that instead of guarding against tiny sizes.

## Split panes

- Tmux-style binary tree inside a window. `SplitRoot` + `FocusedPane` on the window.
- `SplitHorizontal` = vertical divider (left|right), `SplitVertical` = horizontal divider
  (top/bottom).
- Each pane owns its own PTY.
- Bindings: `Prefix+%` split H, `Prefix+"` split V, `Prefix+x` close,
  `Prefix+Arrow` navigate, `Prefix+Tab` cycle.
- Dividers are draggable; reflow is applied on mouse release, not during drag.
- 5-cell minimum pane size.
- Impl: `app_split.go`, `window/split.go`, `render_split.go`.

## Dock

- Two zones: launcher shortcuts (left) and window list (right, after Expose).
- Shortcuts always launch via `focusOrLaunchApp()` — Terminal opens new, others focus existing.
- Window list shows running/minimized windows as title-only entries (no icon).
- It is in the order of `Window.Order`, read with `Manager.InOrder()`: the one in which the
  windows were opened, until a swap or a new tile in tiling mode changes it. `AddWindow()`
  and `SetWindows()` number the windows that have none. `Manager.Windows()` is the z-order,
  which changes with each focus: never count windows for the user with it.
- Dock, number keys and exposé count the same list, `dockWindows()`. Exposé does not show
  minimized windows but keeps their numbers free; with a filter the numbers count the
  matches (`exposeWindows()`).
- `updateDockRunning()` runs at the end of `Update()`, when the focus is settled. Earlier,
  the dock would be one message behind.
- A minimized window has the focus only while its menu in the dock is open. `Update()`
  then moves it on with `FocusNextVisible()`.
- `MinimizeToDock` config controls whether minimized windows show up.
- `BaseItems` keeps the original items so we can rebuild after `hideDockApps` toggles.
- Project-specific entries come from `.termdesk.toml` `[[dock]]` (optional `position`).

## Widgets

- Built-ins: CPU, Memory, Battery, Notification, Workspace, Clock, Hostname, User.
- `enabled_widgets` config picks which ones show and in what order.
- Custom shell widgets via `[[custom_widgets]]` in `config.toml`.
- Custom widgets support `onClick` (e.g. `onClick = "lazygit"`).
- Settings panel "Widgets" tab for toggling.

## Wallpaper

Four modes: `theme` (default pattern), `color` (solid hex), `pattern`
(custom char + fg/bg), `program` (live terminal command — `cmatrix`, `pipes.sh`,
`asciiquarium`, …).

Program mode runs a headless `*terminal.Terminal` behind all windows. Auto-restarts
on exit. Uses `wallpaperTermID = "__wallpaper__"` sentinel.

Config keys: `wallpaper_mode`, `wallpaper_color`, `wallpaper_pattern`,
`wallpaper_pattern_fg`, `wallpaper_pattern_bg`, `wallpaper_program`.

Impl: `wallpaper.go` + `renderWallpaperTerminal` in `render_frame.go`.
`WallpaperConfig` is threaded through the rendering pipeline.

## Image passthrough

Three protocols, all optional and detected at startup:

- **Kitty graphics (APC)** — placements persist across frames in Kitty's
  separate layer. Deferred placements (`Hidden: true`) are shown on the next
  Update via `RefreshAllPlacements`. Guest image IDs are remapped to host IDs
  to avoid collisions between windows. All output waits in the `KittyPassthrough`,
  and `kittyOutput` takes it out only when Bubble Tea writes it. Never pass it on in
  a message or a command: they can overtake each other, and an image that is shown
  before it has arrived stays invisible.
- **Sixel (DCS)** — fire-and-forget: each image is sent once, positioned by its
  line, `imageDelay` after it arrives. The frame that is due next would draw over
  the pixels otherwise. `RefreshAllImages` can draw stored images again, always
  truncated via `truncateSixelBands()` (raster attributes can be wrong), but only
  iTerm2 images are stored.
- **iTerm2 (OSC 1337)** — images are stored and drawn again with each refresh.
  A file in parts (`MultipartFile=`, `FilePart=`, `FileEnd`, the default of imgcat) is
  put together and sent as one `File=`, which WezTerm knows, too. Files without
  `inline=1` are downloads: they are sent once and take no space on the screen.

Image positions count from `Terminal.LinesScrolled()`, which never stops growing;
`ScrollbackLen()` stops at the size of the history. `Model.imageAreas()` knows where
each window or pane is, and which windows cover a part of it (`above`). Kitty images know
their size, so only those that are covered are hidden. Sixel and iTerm2 images don't, so all
images of such a window are. `Update()` refreshes them after each message that has changed
the layout (`windowLayoutKey()`). Moving a window over drawn pixels needs `tea.ClearScreen`.
Kitty images are refreshed at once within `Update()`, `ImageRefreshMsg` is for the others.
`imageCover()` is what covers images besides windows: a menu or a dialog hides all of them,
the quake terminal those below it. Something new that covers windows belongs there. And
`imageAreas()` must list the windows of other workspaces, as not visible: a window that is
missing there loses its images.

All that Bubble Tea writes goes through `Model.Output()`. `KeepImages` makes `CSI J` of its
`CSI 2 J`, because terminals forget all kitty images with that, and places them again when a
frame has scrolled a part of the screen: that moves images, and cannot be switched off.
Sixel and iTerm2 images beside a window that scrolls are still displaced until the next
refresh.

Cursor advancement after an image must use newlines (`\n`), not CUD (`\x1b[NB`) —
CUD stops at the bottom margin without scrolling, and we need text to move up
to make room. Images sent with `tea.Raw()` go through `keepCursor()`, see the
gotcha about raw output.

When placements are cleared (e.g. `clear`), send `ImageClearScreenMsg` so the
Update loop triggers `tea.ClearScreen` — BT's diff renderer can't see stale
sixel pixels injected via `tea.Raw()`.

8-bit DCS/ST (`\x90`, `\x9c`) are handled alongside the 7-bit variants.
Graphics diagnostics use the configured central debug log; there are no
unconditional `/tmp` logs. Kitty file/shared-memory transports are rejected;
clients should negotiate direct transmission. Images and partial APCs are bounded.
All scanners of the output find the end of a string with `stringEnd()` and hold back an
unfinished one with `holdString()`. The rest of one that is too long is dropped, or the
emulator would print it, and like in other terminals the next sequence ends a string, or
Ctrl+C within an image would leave the window blank.

## Workspaces

- Auto-save every 60s via `tea.Tick`.
- Per-project file: `{project}/.termdesk-workspace.toml`.
- Global: `~/.config/termdesk/workspace.toml`.
- Project auto-start: `.termdesk.toml` with `[[autostart]]` and `[[dock]]` sections.
- Auto-start dedupes by command name and fires in a separate Update cycle
  (`AutoStartMsg`) after workspace restore.
- `order` in the file is the place of a window in the dock. Windows without it get their
  numbers in z-order.
- Keys and pastes that arrive before the workspace is restored and auto-start has run wait
  in `Model.typedEarly`, too: on the empty desktop, letters are window-management keys. A new
  message type for user input belongs into that switch in `handleUpdate()`.
- `setTerminals()` exchanges the terminals when the workspace changes: the quake terminal and
  the wallpaper belong to all of them. `fitWindows()` lays out the windows that come back,
  because the screen may have another size now.
- Switching keeps the old workspace running in `backgroundWorkspaces`. A
  `PtyClosedMsg` of one of its terminals is kept there and replayed on resume.

## Gotchas collected the hard way

- `range string` yields byte indices, not display positions. Use a counter.
- `len(string)` is a byte count and `utf8.RuneCountInString()` counts code points.
  Neither is a display width, use `textwidth.String()`.
- `Cell.Style.Bg` can be nil (meaning "default"). `renderTerminalContent` takes
  `defaultFg, defaultBg` precisely for this case.
- Caps lock: `msg.String()` returns uppercase. Normalize with `strings.ToLower(key)`
  outside copy mode; copy mode deliberately keeps the uppercase form because
  it matters (Y vs y, N vs n, …).
- VT emulator `SendKey` / `SendMouse` write to an `io.Pipe` — you need the
  `inputForwardLoop` goroutine running or writes block.
- `SendMouse` checks mouse mode first. Don't fall back to arrow keys for
  scroll — it double-scrolls under apps that already handle the wheel.
- `hexToColor`: don't use `fmt.Sscanf`; the hand-rolled nibble parser is ~10×
  faster and this is on hot paths.
- Battery paths: Android/Termux uses `/sys/class/power_supply/battery`, not
  `BAT0`/`BAT1` — discover dynamically.
- On Termux, `go run` fails with `unexpected e_type: 2`. Build with
  `GOOS=android` (Bionic linker needs 64-byte TLS alignment).
- Minimum window size is 40×10, enforced in `window/drag.go` `ApplyDrag`.
- Animations only draw. Set `w.Rect`, `w.Minimized`, … *before*
  `startWindowAnimation()`: the dock entry appears immediately and the end of an
  animation cannot undo what the user did meanwhile. To place a window without an
  animation, call `finishWindowAnimation()` first. `Update()` starts the ticks:
  each `tickAnimation()` returned by an action would be a second chain of them. A window that
  is closed is gone at once, so that the next keys reach the next one:
  `closeWithAnimation()` only animates a picture of it (`closedWindow`).
- Never override `TERM` for child PTYs. `ssh` forwards `$TERM` verbatim, so a
  host-specific terminfo name (`xterm-kitty`) breaks every ncurses app on
  remotes that lack the entry — `htop` over ssh dies with "Error opening
  terminal: xterm-kitty". Children get `xterm-256color` from `NewPtySession`,
  which is what the emulator actually is. Graphics hints belong in
  `TERM_PROGRAM` / `LC_TERMINAL` / `ITERM_SESSION_ID` — build them in one
  place, `Model.graphicsEnv()` in `app_terminal.go`.
- Sixel cursor advance uses `\n`, not CUD — see image passthrough section.
- `tea.Raw()` output that moves the cursor must put it back in the same write
  (DECSC/DECRC, `keepCursor()`). BT moves the cursor relative to where its last
  frame left it, so the next text would land somewhere else.
- `AttrUnderline` takes the bit of ultraviolet's `AttrRapidBlink`: convert styles
  with `terminal.Attrs()`, never copy `Style.Attrs`.
- The emulator rewraps the screen on every resize and drops colored blanks at the
  end of rows. `colorfill.go` carries them through.
- `BufferToString` must write exactly as many columns as the buffer has: it skips the
  second cell of a wide character, and draws a blank if something covers that cell.
- The emulator does not relay OSC 52 clipboard writes to the host by itself.
  `extractOSC52()` in `terminal.go` intercepts them first, decodes the base64, and
  the app relays the text to the host via `TerminalClipboardMsg` → `osc52SetCmd`.
  Without this, copying from any app that has no local clipboard access (Claude Code
  over ssh, tmux, nvim with `clipboard=osc52`) silently does nothing. The wallpaper
  terminal is deliberately excluded.
- `internal/vtfix` holds every correction to `cvt`; call `vtfix.Install` on each
  emulator fed by child output, and pass that output through `vtfix.ControlsFirst` and
  `vtfix.WholeCharacters`. Without them (all still true in cvt v1.1.0):
  - REP (`CSI n b`) only remembers single-byte characters, so `─` + REP repeated
    the last ASCII letter (`─eeeee` rules in Claude Code).
  - During synchronized output (mode 2026) `CellAt`/`CursorPosition` return the
    previous frame, which misplaces images and breaks REP. Termdesk holds frames
    back itself (`syncOutput`), so the emulator must stay live.
  - DA1 and XTSMGRAPHICS always claim sixel support, and kitty graphics queries are
    answered with OK, whatever the host can show.
  - `CSI 5 n` is answered with `CSI ? 0 n` instead of `CSI 0 n`.
  - In the legacy keyboard encoding a key sends nothing when xterm would ignore
    its modifiers (Shift+Backspace, Ctrl+Tab, Alt+Shift+letter): use
    `vtfix.SendKey`.
  - `CSI 3 J` erases only the emulator's own scrollback, not the ring in
    `history.go`, and `CSI 2 J` saves the screen to it, even right after `CSI 3 J`.
  - A control character in the middle of a sequence overwrites the command of the parser:
    `CSI 2 BS D` becomes `CSI L`. No handler can correct that, so `ControlsFirst` puts it
    in front of the sequence. For that, `holdIncomplete()` keeps an unfinished escape or
    CSI sequence (up to 1 KB) in `heldTail`: the emulator only gets whole ones.
  - A broken UTF-8 character (Latin-1 output) swallows the next one to three bytes, also
    line breaks and ESC. The bytes 80–9F are executed as controls: 9D, a letter in
    Windows-1250, begins a string and swallows the text behind it. `WholeCharacters` puts
    U+FFFD in their place, as other terminals do, except for 9C and for 90 before a sixel
    image.
  - The pending wrap after a full row outlives IL, DL, ICH, DCH, ED, EL 1/2 and `ESC M`, so
    that the next character is a row too low, and IL and DL move the cursor down by the top
    margin. The state is the private field `atPhantom`, which `installWrap` changes by
    reflection. `TestWrapEnds` and `TestWrapStays` list what xterm does.
- The decoder of ultraviolet, corrected in `pasteFilter` (`session/input.go`):
  - It panics on `\x9bM` and exactly three more bytes at the end of a read, and that ends
    the app. Sequences without a meaning go behind the M, not to the end of the read: a
    character can end with 0x9B (`ěMa漢`), and the read may stop within the next one.
  - It waits 50 ms after `ESC x` (Alt+x), and begins again with all other input, so a held
    Alt key had no effect until its release. A second ESC makes it the same key, but longer
    than what the decoder waits for. Not for characters that begin or end a sequence, and
    not across two reads: Escape and a later key are two keys.
- `PtySession.Close()` hangs up the shell and closes the PTY only when that has ended, or
  after 150 ms. A shell that first sees the end of its input exits without passing the hangup
  on, and its background jobs run for ever. Until then the terminal works, because Neovim
  asks it something at its end. Never hang up what runs in the shell before the shell: that
  would go on with the next command of `sleep 3600; shutdown`. So jobs of a shell within the
  shell can survive, though far less often than in a plain terminal.
- The viewer of the clipboard history reads the text from a temporary file. It can be a
  password: `removeViewedText()` deletes it with the window, and `removeUnsavedTexts()` at the
  end of termdesk. New ways to remove a window must call it. `closeAllTerminals()` must not:
  the check before a restart in place calls that while the old build still runs.
- The emulator answers queries (DA1, `CSI ? u`, …) through an unbuffered pipe
  while its lock is held. An emulator that nobody reads from hangs forever on the
  first query, so never feed one untrusted or child output without a reader.
- The kitty keyboard protocol and modifyOtherKeys outlive the program that enabled
  them, like mouse modes: `releaseOrphanedKeys()` restores the legacy encoding.
- Mouse modes outlive the program that set them. When ssh drops under a remote
  TUI, the DECRST never arrives and the shell gets wheel reports typed in as
  `65;20;67M`. `Terminal` records the foreground process group on mouse enable
  and `releaseOrphanedMouse()` resets the emulator's mouse modes once that
  group is gone — checked before every mouse decision. Linux only (`/proc`).

## Config

- User config: `~/.config/termdesk/config.toml`.
- Parser is hand-rolled (`[section]` support, no external TOML dep).
  Read values with `tomlval.Unquote` / `Strings` (comments, quotes, escapes) and
  write them with `tomlval.Quote`; `%q` garbles Nerd Font icons.
- Adding a setting: touch `UserConfig` struct, `parseConfig()`, `SaveUserConfig()`,
  read it in `internal/app/app.go` `New()`, add a settings-panel entry if useful.
- Themes: `ParseColors()` pre-parses hex → `color.Color`; access via `theme.C()`.
  15 built-in themes (see `internal/config/theme.go`). Users can drop
  `<name>.toml` into `~/.config/termdesk/themes/` — `LoadCustomTheme()` reads
  it and `GetTheme()` prefers custom files over built-ins of the same name.
  `ThemeNames()` merges built-ins + custom so the View menu / Settings panel
  picks custom themes up automatically. Field names in the TOML mirror the
  `Theme` struct (snake_case accepted); see `theme_custom.go`.

## Tests

```bash
go test ./...                       # everything
go test ./internal/app/ -v
go test ./internal/workspace/ -v
```

- PTY-interaction tests use real binaries (e.g. `/bin/echo`).
- `TestMain` in `internal/app` gives the tests an empty home directory and `/bin/sh`.
  With the user's own shell, every test window started a login shell with all its
  plugins, enough of them to hit the process limit of the desktop session.
  Settings cannot be saved there, or each test would change them for those after it: one
  that needs saved settings sets `TERMDESK_CONFIG_PATH` to a file of its own.
  Programs that tests start (`less`, `htop`, …) have stand-ins there. Don't click on an entry
  of the launcher: it starts a program of the user, with the home directory of the test.
- Tests of animations call the `completeAnimations()` helper to drain the spring scheduler.
  `setupDesktop()` switches animations off.
- Switching the workspace changes the working directory of the process and saves the old one
  in the background: call `t.Chdir(".")` first and `waitSaved()` after it.
- A stand-in for a terminal with images has to get its output through `Model.Output()`.
- Workspace tests use `t.TempDir()` for isolation.
- A model from `New()` holds keys until `WorkspaceRestoreMsg`: use `setupReadyModel()`, or
  set `workspaceRestorePending = false`.
- `TestCopyModeHelp` uses each key that the Copy tab of the help and the README name, and
  compares the effect with the description, in both directions. A new kind of effect needs
  words in `effectInCopyMode()` and in the list `effects`.
- `appEvents` (`session/input_test.go`) runs the real input path of the app, one read for
  each piece of input. `startAttach()` takes what the terminal sends when the client asks
  for mode 2026. In `scripts/test-e2e.py`, `Client(answers=ANSWERS)` is a terminal that
  answers everything.
- Sockets of tests go into `shortTempDir()`: on macOS their path has room for 103 bytes, and
  `TMPDIR` is long. And a pipe holds only 8 KB if the user has many of them open, so read
  from it while the test writes.
- Each emulator holds a 4 MB parser buffer until it is garbage collected. Close
  terminals in loops and drop the references (`t.Cleanup` keeps them). A Bubble Tea program
  keeps 6 MB for up to a minute after its end, because of its ticks. Run the tests under a
  memory limit:
  `systemd-run --user --scope -p MemoryMax=6G -p MemorySwapMax=0 go test ./...`
- The whole suite honours `TERMDESK_CONFIG_PATH` / `TERMDESK_HOME` so it never
  touches a real user config.
- `go test ./internal/app/` compares `testdata/golden/*.golden` using a fixed
  app registry and executable index. Regenerate explicitly with
  `go test ./internal/app -run '^TestGolden' -update` after reviewing the change.

## Adding a keybinding

1. Field on `KeyBindings` in `internal/config/userconfig.go`.
2. Default in `DefaultKeyBindings()`.
3. Case in `parseKeybinding()`.
4. Save path in `SaveUserConfig()` (skip if equal to default).
5. Handler in the appropriate `Update()` branch in `app.go`.

After the prefix, the keys in `prefixKeys` belong to `handlePrefixAction()` itself, whatever
they are configured for. The help leaves out what they hide.

## Persistence and trust

- `internal/fileutil` provides private atomic replacements and filesystem locks.
  Use `config.UpdateUserConfig` for read-modify-write operations, preserving
  unrelated concurrent history/settings updates.
- Capture snapshots once in the UI; compress and write in the save worker.
  Buffers are namespaced by canonical workspace path and cleanup only removes
  that namespace's unreferenced files. Do not sweep legacy shared buffers.
- Resolve save destinations from `activeWorkspacePath`, including global paths
  and projects without `.termdesk.toml`.
- Never inject `:wall`, `:mksession`, or other keystrokes into editors to save a
  workspace. Only cooperating bundled apps receive a state request.
- Files discovered on disk must have matching path/content approval before
  launching commands. `termdesk trust PATH` records explicit approval;
  generated saves approve only their exact generated bytes. Do not approve a
  file by rereading it after an atomic write (a replacement could be approved).
- `python3 scripts/test-e2e.py` uses isolated Unix sockets and controlling PTYs;
  it does not inspect, attach to, or signal existing user sessions.
