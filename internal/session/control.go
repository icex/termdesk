package session

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/icex/termdesk/internal/clientenv"
)

// ControlPath returns the path of the socket for requests to a session. A client
// that is attached stays when something else connects to it.
func ControlPath(name string) string {
	return filepath.Join(SocketDir(), sanitizeSessionName(name)+".ctl")
}

// Restart makes another build of termdesk go on with a session. It returns when
// that has taken over, or if the session stays as it is.
func Restart(name, binary string) error {
	if !SessionExists(name) {
		return fmt.Errorf("session %q not found", name)
	}
	conn, err := net.Dial("unix", ControlPath(name))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("session %q was started by a version of termdesk that cannot restart in place; its programs keep running", name)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := WriteMsg(conn, MsgRestart, []byte(binary)); err != nil {
		return err
	}
	_, reason, err := ReadMsg(conn)
	if err != nil {
		return fmt.Errorf("session %q does not answer: %w", name, err)
	}
	if len(reason) > 0 {
		return errors.New(string(reason))
	}
	return nil
}

// AwaitRestart runs in the app. It calls restart when the server wants another
// build to go on as the app; that returns only if it fails.
func AwaitRestart(restart func(binary string) error) {
	path, inSession := strings.CutSuffix(os.Getenv(clientenv.PathVar), ".env")
	for inSession {
		conn, err := net.Dial("unix", path+".ctl")
		if err != nil {
			return
		}
		err = WriteMsg(conn, MsgHello, nil)
		for err == nil {
			var binary []byte
			if _, binary, err = ReadMsg(conn); err == nil {
				err = WriteMsg(conn, MsgResult, []byte(restart(string(binary)).Error()))
			}
		}
		conn.Close()
		time.Sleep(20 * time.Millisecond) // the server has been replaced
	}
}
