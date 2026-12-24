package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/arafathusayn/herdsman/internal/sys"
)

// shutdownRequest asks a daemon of any version to stop. Its bytes are a
// compatibility contract: a daemon already released must understand it, and so
// must every later one, so neither side may change the method, the path, the
// content type or the body. It has no Herdsman-Version header, because a
// daemon refuses every version but its own.
const shutdownRequest = "POST /rpc/herdsman.daemon.v1.MessageService/Shutdown HTTP/1.1\r\n" +
	"Host: herdsman\r\n" +
	"Content-Type: application/json\r\n" +
	"Content-Length: 17\r\n" +
	"Connection: close\r\n" +
	"\r\n" +
	`{"reason":"stop"}`

// maxShutdownReply bounds what is read of the answer.
const maxShutdownReply = 64 << 10

// cannotAsk is why the account lock's daemon may not be asked over its socket
// to stop, or nil. The lock must name a process, and this private home with
// its own socket.
func (s *Supervisor) cannotAsk(l AccountLock) error {
	if l.PID <= 1 {
		return errors.New("the account lock names no process")
	}
	if socket := SocketPath(s.PrivateHome); l.PrivateHome != s.PrivateHome || l.Socket != socket {
		return fmt.Errorf("the account lock names the private home %q and the socket %q, not %q and %q", l.PrivateHome, l.Socket, s.PrivateHome, socket)
	}
	return nil
}

// askToStop stops the lock's daemon when checkIdentity refuses to signal it,
// such as another version's after an upgrade: the daemon is asked over its
// socket and ends itself, so no other process can be hit. Only the free
// account lock counts as stopped, whatever the daemon answered. Otherwise the
// refusal is returned with what became of the question; nothing is signalled.
func (s *Supervisor) askToStop(l AccountLock, refusal error) error {
	mayStop, outcome := s.sendShutdown(l)
	if ended, err := s.ended(l, mayStop); ended || err != nil {
		return err
	}
	return fmt.Errorf("%w. %s", refusal, outcome)
}

// sendShutdown sends shutdownRequest once, on the very connection whose peer
// it has checked, within the command's deadline. It reports whether the daemon
// may be stopping, which is so too when the answer is lost, and says what
// happened.
func (s *Supervisor) sendShutdown(l AccountLock) (mayStop bool, outcome string) {
	notAsked := func(why error) (bool, string) {
		return false, fmt.Sprintf("It was not asked over its socket to stop: %v", why)
	}
	if err := s.cannotAsk(l); err != nil {
		return notAsked(err)
	}
	deadline := time.Now().Add(s.remaining())
	dialer := net.Dialer{Deadline: deadline}
	conn, err := dialer.Dial("unix", SocketPath(s.PrivateHome))
	if err != nil {
		return notAsked(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return notAsked(err)
	}
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return notAsked(errors.New("the socket's peer cannot be checked"))
	}
	peer, err := sys.PeerCredentials(unix)
	if err != nil {
		return notAsked(err)
	}
	if peer.PID != l.PID || peer.UID != os.Geteuid() {
		return notAsked(fmt.Errorf("the socket belongs to pid %d of user %d, not to the lock's pid %d of user %d", peer.PID, peer.UID, l.PID, os.Geteuid()))
	}
	// The daemon may have ended, and its pid passed on, before the connection.
	if held, err := accountLockState(s.Home); err != nil {
		return notAsked(err)
	} else if now, ok := ReadAccountLock(s.Home); !held || !ok || now != l {
		return notAsked(errors.New("the account lock changed"))
	}
	unclear := func(err error) (bool, string) {
		return true, fmt.Sprintf("It was asked over its socket to stop and gave no clear answer (%v); it still holds the account lock", err)
	}
	if _, err := io.WriteString(conn, shutdownRequest); err != nil {
		return unclear(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, maxShutdownReply)), nil)
	if err != nil {
		return unclear(err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusOK:
		return true, fmt.Sprintf("It agreed over its socket to stop, but still holds the account lock after %s", s.wait())
	case res.StatusCode < 400:
		return unclear(errors.New(res.Status))
	}
	var failure struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(res.Body).Decode(&failure)
	return false, fmt.Sprintf("It was asked over its socket to stop and refused (%s): %q", res.Status, clip(failure.Message, 300))
}
