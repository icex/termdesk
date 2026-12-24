# Restart in Place Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `termdesk restart [NAME]` and a menu entry move a running session to the installed build while its programs keep running.

**Architecture:** The app pauses its terminals, writes their state to a private file and execs the new build, which adopts the inherited PTYs. Then the server does the same with its listening sockets and the app's PTY. A control socket next to the session socket carries the request, so asking never disconnects the attached client.

**Tech Stack:** Go 1.26, `syscall.Exec`, `golang.org/x/sys/unix`, `charm.land/cvt` v1.1.0, Bubble Tea v2, Python e2e script.

**Spec:** `docs/superpowers/specs/2026-12-24-restart-in-place-design.md`

## Global Constraints

- Every program keeps its process ID and its terminal.
- Any failure before the exec leaves the old processes running and tells the user why.
- After the exec, state that cannot be restored costs that state, never a program.
- Sessions of builds without this feature are refused and left alone: never connect to their main socket, that would disconnect their client.
- State files are 0600, in the 0700 session directory, and are deleted once read.
- Close-on-exec is cleared only right before the exec, and set again if it fails.
- Where a PTY read cannot be interrupted (`pollable()` fell back), refuse the restart.
- No emulator without a reader; `vtfix.Install` on each one; no model mutation in `View()`.
- Tests run with a memory limit, an isolated home and isolated sockets, one test process at a time: `systemd-run --user --scope -p MemoryMax=6G -p MemorySwapMax=0 -p TasksMax=1500 env HOME=$(mktemp -d) GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) go test …`. Never touch the user's sessions.
- Commits go to the local branch `restart-in-place`, author and committer `Ice <icex@users.noreply.github.com>`. Nothing is pushed.

## Review Focus

1. A program prints heavily during the switch: no byte lost or doubled (Task 6).
2. A program exits during the switch: its window closes as usual, no zombie stays (Task 6).
3. The installed build is older and does not know the state version or the flag: refused, session continues (Task 4).
4. A second restart is asked for while one runs: refused with "restart already in progress" (Task 5).
5. The restart is typed in a pane of the same session, and the installed binary was replaced or deleted: works with the new file, or refuses (Tasks 5 and 6).

## Files

| File | Responsibility |
|---|---|
| `internal/handover/handover.go` | state types, version, private file, descriptor flags |
| `internal/terminal/state.go` | capture and rebuild one terminal |
| `internal/terminal/pause.go` | stop and continue a terminal's loops |
| `internal/terminal/pty.go` | adopt an inherited PTY |
| `internal/app/restart.go` | capture and rebuild the model |
| `internal/session/control.go` | control socket, request, replies |
| `internal/session/server_restart.go` | server state and exec |
| `cmd/termdesk/restart.go` | command, flags, exec of the app |

---

### Task 1: Terminal state

**Files:** Create `internal/handover/handover.go`, `internal/terminal/state.go`, `internal/terminal/state_test.go`; modify `internal/terminal/terminal.go` (record modes in the `EnableMode`/`DisableMode` callbacks, let `inputForwardLoop` divert replies).

**Interfaces — produces:**
- `handover.Terminal{Fd, Pid, Cols, Rows int; Main, Alt []Line; History []Line; Scrolled int; Cursor, AltCursor Cursor; Modes []Mode; Setup, Pending string; Title, AppState string; KeyOwners, MouseOwner …}`. `Setup` holds pen, margins, cursor style, keyboard protocols and colours as escape sequences; `Pending` is the unfinished end of the output (`heldTail` and the partial sixel, OSC and APC buffers).
- `handover.Line{Text string; Runs []Run}`; colours are strings: `""`, `"b3"` (basic), `"i200"` (indexed), `"#rrggbb"`.
- `func (t *Terminal) CaptureState() (handover.Terminal, error)`; the terminal must be paused and stays usable afterwards.
- `func (t *Terminal) restoreState(s handover.Terminal)`, called before the loops start.

Approach: modes come from the callbacks; pen, margins and cursor style from DECRQSS and the kitty flags from `CSI ? u`, with the replies diverted from the program. On the alternate screen, read its cells, leave with `CSI ? 1047 l`, read the main screen, enter again and redraw. Restoring draws the main screen, sets the cursor, enters with `CSI ? 1049 h` and draws the alternate one. Callbacks to the app are not set while restoring, and replies to the program are dropped.

- [ ] **Step 1: Failing tests.** `TestStateRoundTrip` feeds each case to a terminal, captures, restores into a new one, and requires equal cells on both screens, cursor, history, `LinesScrolled()`, title and mouse mode; then feeds the same further output to both and requires equality again. Cases: plain text with 5000 lines of history; all SGR attributes and the three colour kinds; wide characters, emoji and combining marks; scroll region with origin mode; alternate screen over a used main screen, left afterwards with `CSI ? 1049 l`; output cut inside UTF-8, CSI, OSC 52 and sixel.
- [ ] **Step 2: Failing tests.** `TestStateKeepsInputEncoding`: after a restore, Up sends `\x1bOA` with DECCKM set, Shift+Enter is encoded with kitty flags and with modifyOtherKeys 2, `Paste` is bracketed with mode 2004, the wheel is reported with 1000 and 1006. `TestCaptureLeavesTerminalUsable`: after a capture the source terminal shows the same cells, and the program received no byte.
- [ ] **Step 3:** Run `go test ./internal/terminal -run 'State|Capture'`; expect a build failure for the missing names.
- [ ] **Step 4:** Implement.
- [ ] **Step 5:** Run the package with `-race`; expect PASS.
- [ ] **Step 6:** Commit "Capture and rebuild the state of a terminal".

### Task 2: Pause, continue and adopt

**Files:** Create `internal/terminal/pause.go`, `internal/terminal/pause_test.go`; modify `internal/terminal/pty.go` (`cmd *exec.Cmd` becomes `proc *os.Process`), `internal/terminal/terminal.go` (`ReadOnce`, `writeLoop`).

**Interfaces — produces:**
- `func (t *Terminal) Pause(timeout time.Duration) error`: interrupts the read with a deadline, waits until the output queue is processed and the input queue is written. On timeout it resumes and returns an error naming the program.
- `func (t *Terminal) Resume()`.
- `func Adopt(s handover.Terminal, cellW, cellH int) (*Terminal, error)`: checks that the descriptor is a PTY master, else returns an error.
- `ReadOnce` blocks while paused and never reports the interruption as the end of the output.

- [ ] **Step 1: Failing tests.** `TestPauseLosesNothing`: `seq 1 200000` paused and resumed 20 times gives every line once. `TestPauseTimesOut`: a program that never reads, with a full input queue, gives an error and still works later. `TestAdopt`: duplicate the descriptor of a running `cat`, adopt it, type, read the echo, close it, and find the process gone and reaped. `TestAdoptRejectsOtherFiles`: a regular file gives an error and is not closed.
- [ ] **Step 2:** Run them; expect a build failure.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the package with `-race -count=3`; expect PASS.
- [ ] **Step 5:** Commit "Pause terminals and adopt inherited ones".

### Task 3: Model state

**Files:** Create `internal/app/restart.go`, `internal/app/restart_test.go`; modify `internal/app/app_init.go` and `app_update.go` (`WorkspaceRestoreMsg` takes the handover instead of the workspace file and skips autostart).

**Interfaces**
- Consumes: Tasks 1 and 2.
- Produces: `handover.App{Version int; Active Workspace; Background []Workspace; Quake *Terminal; QuakeVisible bool; Clipboard []string; InputMode string; Width, Height int}` with `Workspace{Path, Dir string; SaveBlocked bool; Windows []Window; FocusedID string; Terminals map[string]Terminal; PaneRedirect map[string]string}`; `Window` has every field of `window.Window` except `Content`, and the split tree in the form of `window.EncodeSplitTree`.
- `func (m *Model) pauseForRestart() (handover.App, error)`, `func (m *Model) resumeAfterFailedRestart(err error) tea.Cmd` (continues and shows a notification), `func NewResumed(s handover.App) Model`.

Leave copy mode, finish animations and close the wallpaper terminal before the capture; `initWallpaper` starts it again on both sides. An exited window keeps its screen without a program. A terminal whose `Adopt` or `restoreState` fails or panics is adopted with an empty screen and gets a SIGWINCH.

- [ ] **Step 1: Failing tests.** `TestRestartKeepsWindows`: maximized, snapped, minimized, renamed, exited and split windows, a background workspace and an open quake terminal come back with equal fields, focus and `View()` text. `TestRestartWithDamagedState`: one terminal with invalid state leaves all programs running and the others intact. `TestFailedRestartContinues`: after `resumeAfterFailedRestart` typing works and the notification has the reason. `TestRestartDoesNotAutostart`.
- [ ] **Step 2:** Run them; expect a build failure.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the package with `-race`; expect PASS and unchanged goldens.
- [ ] **Step 5:** Commit "Capture and rebuild the desktop".

### Task 4: Exec of the app

**Files:** Create `cmd/termdesk/restart.go`, `cmd/termdesk/restart_test.go`; modify `cmd/termdesk/main.go`, `internal/handover/handover.go`.

**Interfaces — produces:**
- `func handover.Save(dir string, v any) (path string, err error)`, `func handover.Load(path string, v any) error` (deletes the file), `func handover.Peek(path string, v any) error` (keeps it), `const handover.Version = 1`, `func handover.Inherit(fds []int) (undo func(), err error)`.
- `func handover.Exec(binary string, args []string, fds []int) error`: returns only on failure, with the flags undone.
- `termdesk --check-handover FILE` prints `termdesk-handover 1`, exits 0 only if it can load the file and draw a frame from it, and touches no descriptor or program.
- `termdesk --app --resume FILE`.

The old app runs the check with a 5 second limit and requires that exact line, so that a build that merely exits 0 is refused.

- [ ] **Step 1: Failing tests** with small stand-in executables. `TestCheckRefuses`: a missing file, a directory, `/bin/true`, a script that hangs, one that prints version 2, and one that exits 1 each give an error within 6 seconds and leave no state file. `TestInheritUndo`: all descriptors are close-on-exec again. `TestStateFileIsPrivate`: mode 0600.
- [ ] **Step 2:** Run them; expect a build failure.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `go test -race ./cmd/termdesk ./internal/handover`; expect PASS.
- [ ] **Step 5:** Commit "Replace the app with another build".

### Task 5: Control socket, server and clients

**Files:** Create `internal/session/control.go`, `internal/session/server_restart.go`, tests for both; modify `internal/session/server.go` (`cmd` becomes `proc *os.Process`, second listener, `cleanup`), `client.go`, `protocol.go`, `session.go`, `adapter.go`.

**Interfaces — produces:**
- `func ControlPath(name string) string` → `<name>.ctl`; `ListSessions` ignores it, `runningServer` removes it with the other stale files.
- `func Restart(name, binary string) error` for command and menu; without a control socket: `session "x" was started by a version of termdesk that cannot restart in place; its programs keep running`.
- `const MsgRestart byte = 'U'` (server → client, payload: path of the binary).
- `Server.resume(state)` for `termdesk --server NAME --resume FILE`; `NAME` stays right after `--server`, so that older clients recognize the session.

Sequence: the server passes the request to the app over the app's control connection; the app answers with an error or execs; the new app reports `resumed` within 10 seconds; the server answers the requester, sends `MsgRestart` to the attached client, checks the build and execs itself with both listeners, the app's PTY and PID and its `termModes`. The new app gets the injected DECRQM replies like a new one. A client that receives `MsgRestart` restores its terminal and execs `BINARY attach NAME`; its connection waits in the listener's backlog. If only the server's exec fails, it continues with the new app and says so.

- [ ] **Step 1: Failing tests.** `TestRestartKeepsAppAndSocket` (same server PID, app PID and socket inode), `TestRestartRefusals` (no control socket: the attached client stays connected; second request while one runs: `restart already in progress`; app reports an error: passed on word for word), `TestClientFollowsRestart`, `TestModesSurviveServerRestart`, `TestOldClientSurvivesUnknownMessage`.
- [ ] **Step 2:** Run them; expect a build failure.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `go test -race ./internal/session`; expect PASS.
- [ ] **Step 5:** Commit "Restart sessions in place".

### Task 6: Command, menu, end to end, notes

**Files:** Modify `cmd/termdesk/main.go` (usage text, `restart`), `internal/menubar/menubar.go`, `internal/app/app_actions.go`, `scripts/test-e2e.py`, `README.md`, `CLAUDE.md`.

- `termdesk restart [NAME]`: without a name the session it is typed in (from the path in `clientenv.PathVar`), else `default`. The binary is the one that runs the command.
- File menu, after Detach: `Restart (keeps programs)`, action `restart`. It uses the path the app was started from, so that it picks up the newly installed file.

- [ ] **Step 1: Failing end-to-end checks**, on isolated sessions with two builds that differ in `-ldflags -X main.buildID`:
  - a shell with a variable set, nvim with unsaved text and a full-screen Python program keep PID, content and input over three restarts; the variable is still set; the server and the app run the second build (`/proc/PID/exe`);
  - a counter that prints 200,000 numbered lines across a restart into a file and the screen shows the last lines in order, none twice;
  - a program that ends during the switch closes its window and leaves no zombie;
  - the number of open descriptors of server and app is the same after restarts 1 and 3;
  - a build that fails the check, and a deleted binary, leave the session working and print the reason;
  - a session of commit `d2cdf56` is refused, and its attached client stays connected;
  - the command works when typed in a pane, and from the menu.
- [ ] **Step 2:** Run `python3 scripts/test-e2e.py`; expect the new checks to fail with "unknown command".
- [ ] **Step 3:** Implement; regenerate only the goldens that show the File menu, after looking at the difference.
- [ ] **Step 4:** Run the e2e and clipboard scripts, `go vet ./...` and `go test -race ./...`; build for linux, darwin and android. Expect everything to pass.
- [ ] **Step 5:** Describe the restart, the state version and "bump `handover.Version` when the format changes" in `CLAUDE.md`, and the command in `README.md`.
- [ ] **Step 6:** Commit "Add termdesk restart".
