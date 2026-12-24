package handover

// Server is the process that keeps a session alive.
type Server struct {
	Listener, Control int // descriptors of the sockets
	Pty               int // descriptor of the terminal that the app runs on
	Requester         int // descriptor of who waits for the end of the restart

	App     int    // process ID
	Output  []byte // short output of the app with the effect of all that it has written
	Pasting bool   // the user has not finished pasting something
}

// Fds returns all descriptors.
func (s Server) Fds() []int { return []int{s.Listener, s.Control, s.Pty, s.Requester} }
