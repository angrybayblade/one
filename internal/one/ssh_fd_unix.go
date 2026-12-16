//go:build unix

package one

import (
	"errors"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func sendGuest(ctl *net.UnixConn, c net.Conn) error {
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		return err
	}
	var sendErr error
	err = raw.Control(func(fd uintptr) { _, _, sendErr = ctl.WriteMsgUnix([]byte{1}, unix.UnixRights(int(fd)), nil) })
	return errors.Join(err, sendErr)
}
func receiveGuest(ctl *net.UnixConn) (net.Conn, error) {
	var buf [1]byte
	oob := make([]byte, unix.CmsgSpace(4))
	_, n, _, _, err := ctl.ReadMsgUnix(buf[:], oob)
	if err != nil {
		return nil, err
	}
	if n == 0 && buf[0] == sshRateLimitedReply {
		return nil, errSSHRate
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:n])
	if err != nil || len(msgs) != 1 {
		return nil, errors.New("missing guest socket")
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		return nil, errors.New("invalid guest socket")
	}
	f := os.NewFile(uintptr(fds[0]), "guest")
	defer f.Close()
	return net.FileConn(f)
}
