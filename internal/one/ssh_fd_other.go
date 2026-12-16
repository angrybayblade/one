//go:build !unix

package one

import "net"

func sendGuest(*net.UnixConn, net.Conn) error      { return errSSH }
func receiveGuest(*net.UnixConn) (net.Conn, error) { return nil, errSSH }
