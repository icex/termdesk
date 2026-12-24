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
- The terminal whose program got a mouse press gets the whole drag and the release,
  wherever the pointer is by then. Shift + drag selects text instead.
- While `hasActiveOverlay()` is true nothing below an overlay sees the mouse. The
  wheel moves its selection. A new overlay belongs into that function and into the
  `overlays` map of the tests.

## Sessions

- dtach-style client/server over Unix sockets.
- TLV framing: `I` input, `O` output, `R` resize, `D` detach, `S` redraw. Restarts:
  `U` go on as another build, `H` hello of the app, `Y` ready for the end of the input,
  `E` result.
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
    strips per-frame sync markers, wraps coalesced data in one sync block.
  - Everyone else (Termux, plain xterm, …): `clientReadLoopBasic` — rate-limited
    using the sync markers as frame boundaries, 30ms min interval (~33fps cap).
- Server injects a DECRQM reply after child start so BT enables sync wrapping
  even when `SSH_TTY` is set.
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
  (`restarts.filter`). `inputStream` uses the decoder of the app, to agree with it on
  where a key ends.
- The client leaves between two keys and gives its successor the terminal as it is: raw,
  in the modes of the app. Don't reset or probe the terminal in between, bracketed paste
  must stay on. `termModes.replay()` therefore also sends what the app has switched off.
- What is not in `handover.App` or `handover.Terminal` is lost in a restart. New state of
  a model or a terminal that must survive needs a field there, in the capture and in the
  restore. Fields of `window.Window` come along by themselves.
- Bump `handover.Version` when the format changes: a field gets another name or meaning,
  or its zero value would be misread. gob skips fields that one side does not know, so a
  plain new field needs no bump. Builds with different versions refuse each other, and
  the session needs one normal restart.
- `vtstate` reads private fields of `cvt` with reflection. After an update of `cvt` run
  its tests: with other fields every restart is refused.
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
- Compact mode (`Manager.Compact()`, screen < 80×20): every resizable window is
  auto-maximized; leaving compact restores them. Maximize on an auto-maximized window
  promotes it to a real maximize so it stays full-size on the bigger screen.
- Drag motion at the click position is ignored — touch taps send it, and it used to
  un-maximize the window.
- `WindowSizeMsg` never lays out for less than 20×5; a smaller terminal shows the top
  left part. Rendering code can rely on that instead of guarding against tiny sizes.

## Split panes

- Tmux-style binary tree inside a window. `SplitRoot` + `FocusedPane` on the window.
- `SplitHorizontal` = vertical divider (left|right), `SplitVertical` = horizontal divider (top/bottom).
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
  to avoid collisions between windows.
- **Sixel (DCS)** — fire-and-forget: each image is sent once, positioned by its
  line, `imageDelay` after it arrives. The frame that is due next would draw over
  the pixels otherwise. `RefreshAllImages` can draw stored images again, always
  truncated via `truncateSixelBands()` (raster attributes can be wrong), but only
  iTerm2 images are stored.
- **iTerm2 (OSC 1337)** — same fire-and-forget model as sixel. Multipart support
  for `File=`, `MultipartFile=`, `FilePart=`, `FileEnd`.

Image positions count from `Terminal.LinesScrolled()`, which never stops growing;
`ScrollbackLen()` stops at the size of the history. `Model.imageAreas()` knows where
each window or pane is. Moving a window over drawn pixels needs `tea.ClearScreen`.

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

## Workspaces

- Auto-save every 60s via `tea.Tick`.
- Per-project file: `{project}/.termdesk-workspace.toml`.
- Global: `~/.config/termdesk/workspace.toml`.
- Project auto-start: `.termdesk.toml` with `[[autostart]]` and `[[dock]]` sections.
- Auto-start dedupes by command name and fires in a separate Update cycle
  (`AutoStartMsg`) after workspace restore.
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
  each `tickAnimation()` returned by an action would be a second chain of them.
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
  emulator fed by child output. Without it (all still true in cvt v1.1.0):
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
- Close-animation tests must call the `completeAnimations()` helper to drain
  the spring scheduler.
- Workspace tests use `t.TempDir()` for isolation.
- Each emulator holds a 4 MB parser buffer until it is garbage collected. Close
  terminals in loops and drop the references (`t.Cleanup` keeps them), and run the
  tests under a memory limit:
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
