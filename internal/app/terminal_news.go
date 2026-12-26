package app

import (
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
)

// terminalNews tells the app what happens in the terminals, once per frame at most.
// Bubble Tea draws the screen after each message. If every terminal sent its own, more
// could come than the app can draw, and the user's keys would have to wait behind them.
type terminalNews struct {
	mu      sync.Mutex
	pending []tea.Msg
	running bool
}

// terminalNewsMsg are the messages of a frame. Update handles all of them at once.
type terminalNewsMsg []tea.Msg

// add passes on a message that means the same if it comes only once. It does not wait for
// the app, which can wait for the terminal at that moment.
func (n *terminalNews) add(p *tea.Program, msg tea.Msg) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if slices.Contains(n.pending, msg) {
		return
	}
	n.pending = append(n.pending, msg)
	if !n.running {
		n.running = true
		go n.send(p)
	}
}

func (n *terminalNews) send(p *tea.Program) {
	for {
		n.mu.Lock()
		news := n.pending
		n.pending, n.running = nil, len(news) > 0
		n.mu.Unlock()
		if len(news) == 0 {
			return
		}
		safeSend(p, terminalNewsMsg(news)) // returns when the app has drawn what came before
		time.Sleep(16 * time.Millisecond)  // Bubble Tea writes 60 frames per second
	}
}
