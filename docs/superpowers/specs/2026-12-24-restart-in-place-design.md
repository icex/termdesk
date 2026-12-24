# Restart termdesk in place

## Why
Installing a new build only helps new sessions. Restarting a session ends the
programs in it: Claude, nvim, shells. Updating must not cost any of them.

## Goal
`termdesk restart [NAME]` and a menu entry move a running session to the
installed build. Every program keeps its process ID and its terminal.

## Approaches
1. **Both processes `exec` the new build (chosen).** PIDs, children and open
   descriptors survive an exec, so programs notice only a short pause.
2. A separate process that holds the terminals. Also survives app crashes, but it
   is a far bigger rewrite, and that process needs updates too.
3. Save and reopen the workspace. What happens today; it ends the programs.

## Design
- The server keeps its listening socket, the app's PTY, the app's PID and the
  terminal modes it replays to clients. The app keeps the PTY and PID of each pane.
- State goes into a private file; descriptors are inherited, close-on-exec cleared
  only for the exec itself.
- Kept: windows, splits, focus, quake terminal, background workspaces, scrollback,
  screen contents, terminal modes, titles.
- Not kept: images already drawn. A wallpaper program starts again.
- Output produced meanwhile waits in the kernel's PTY buffer.

## Safety
- Before the exec, the new build runs as a check: it must read the saved state and
  accept its version. Otherwise the old processes continue and the user sees why.
- A failed exec returns to the old process, which continues.
- After the exec, state that cannot be restored costs that state, never a program:
  its PTY is adopted with an empty screen.
- Sessions of builds without this feature are refused with an explanation and are
  left alone.

## Tests
End to end: a shell, nvim and a full-screen program keep their PIDs and still take
input; scrollback is there; repeated restarts leak no descriptors; a broken build
and a build that rejects the state leave the session running.

## Builder's calls
File format, protocol message, names of flags, where the menu entry goes.
