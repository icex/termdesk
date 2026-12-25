package handover

import "golang.org/x/sys/unix"

// Client is the process that shows a session in a terminal.
type Client struct {
	Terminal unix.Termios // the settings from before the session, to restore at the end
	Sync     bool         // the terminal supports synchronized output
	Pasting  bool         // the user has not finished pasting something
}
