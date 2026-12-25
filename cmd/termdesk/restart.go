package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/icex/termdesk/internal/app"
	"github.com/icex/termdesk/internal/handover"
	"github.com/icex/termdesk/internal/session"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/widget"
)

// resumeFile returns the file with the state to go on with, if there is one.
func resumeFile(args []string) string {
	if i := slices.Index(args, "--resume"); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// checkHandover tells the build that runs a session whether this one can go on
// with the state in a file.
func checkHandover(path string) error {
	s, err := handover.Peek(path)
	if err != nil {
		return err
	}
	if s.App == nil && s.Server == nil && s.Client == nil {
		return errors.New("the state is empty")
	}
	if s.App != nil {
		if err := app.CheckHandover(*s.App); err != nil {
			return err
		}
	}
	_, err = fmt.Print(handover.Accepted)
	return err
}

// restartSession makes this build go on with a session.
func restartSession(name string) {
	binary, err := os.Executable()
	if err == nil {
		err = session.Restart(name, binary)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "termdesk: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Restarted session %q\n", name)
}

// inputTimeout is how long the app may take to handle what was typed before a restart.
var inputTimeout = 5 * time.Second

// restarts are the requests of the server for another build to go on as the app.
type restarts struct {
	next atomic.Pointer[app.RestartMsg] // begins at the end of the input
}

// request makes another build go on as the app. It returns only if that fails.
func (r *restarts) request(binary string, ready func() error) error {
	failed := make(chan error, 1)
	r.next.Store(&app.RestartMsg{
		Start:  func(s handover.App) error { return execApp(binary, s) },
		Failed: failed,
	})
	if err := ready(); err != nil {
		return err
	}
	select {
	case err := <-failed:
		return err
	case <-time.After(inputTimeout):
		if r.next.Swap(nil) != nil {
			return errors.New("the desktop is busy")
		}
		return <-failed
	}
}

// filter lets a restart begin when the app gets the report that marks the end of its
// input. Bubble Tea reads ahead, but by then everything typed before has been handled.
func (r *restarts) filter(_ tea.Model, msg tea.Msg) tea.Msg {
	if report, ok := msg.(tea.ModeReportMsg); !ok || report.Mode != session.InputEnd {
		return msg
	}
	if restart := r.next.Swap(nil); restart != nil {
		return *restart
	}
	return nil
}

// execApp makes another build go on as the app, in this process. It returns only
// if that fails.
func execApp(binary string, s handover.App) error {
	path, err := handover.Save(session.SocketDir(), handover.State{App: &s})
	if err != nil {
		return err
	}
	defer os.Remove(path)
	widget.StopCommands() // nobody would wait for them after the exec
	if err := handover.Check(binary, path); err != nil {
		return err
	}
	return handover.Exec(binary, []string{"--app", "--resume", path}, s.Fds())
}

// resumedApp returns the app that goes on with the state in a file.
func resumedApp(path string) (app.Model, error) {
	s, err := handover.Load(path)
	if err != nil {
		return app.Model{}, err
	}
	if s.App == nil {
		return app.Model{}, errors.New("the state is empty")
	}
	// The last frame of the build before may have been cut off, in an image or a
	// link or in colored text.
	fmt.Print("\x1b\\\x1b]8;;\x1b\\\x1b[m")
	return app.NewResumed(*s.App, terminal.Adopt), nil
}

// resumedClient goes on with the state in a file when it attaches to a session.
type resumedClient struct {
	session.Adapter
	resume string
}

func (c resumedClient) Attach(name string, _ func() error) error {
	return session.ResumeClient(name, c.resume)
}
