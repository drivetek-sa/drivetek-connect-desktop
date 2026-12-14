//go:build linux

package api

// Drivetek: the socket belongs to the tunnel's owner with mode 0600 (root
// only without an owner), and each connection's peer credentials also
// decide whether it is served. A 0666 socket filtered only after accept let
// any local user fill the listen backlog.

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"

	"github.com/fosrl/newt/logger"
	"golang.org/x/sys/unix"
)

// restrictListener serves only connections from root and the owner UID.
func restrictListener(l net.Listener, socketPath, owner string) (net.Listener, error) {
	uid := -1
	if owner != "" {
		n, err := strconv.ParseUint(owner, 10, 32)
		if err != nil {
			return l, errors.New("API socket owner is not a UID: " + owner)
		}
		uid = int(n)
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		return l, fmt.Errorf("failed to set socket permissions: %w", err)
	}
	if uid >= 0 {
		// Root still connects (it bypasses the mode).
		if err := os.Chown(socketPath, uid, -1); err != nil {
			return l, fmt.Errorf("failed to give the API socket to uid %d: %w", uid, err)
		}
	}
	return &peerCheckListener{Listener: l, owner: owner}, nil
}

type peerCheckListener struct {
	net.Listener
	owner string
}

func (l *peerCheckListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := peerUID(conn)
		if err != nil {
			logger.Debug("API socket: refusing a connection whose peer credentials could not be read: %v", err)
			conn.Close()
			continue
		}
		if uid == 0 || (l.owner != "" && strconv.FormatUint(uint64(uid), 10) == l.owner) {
			return conn, nil
		}
		// Debug, not Warn: any local user could otherwise flood the log.
		logger.Debug("API socket: refusing a connection from uid %d, which does not own this tunnel", uid)
		conn.Close()
	}
}

func peerUID(conn net.Conn) (uint32, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a Unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, credErr
	}
	return cred.Uid, nil
}
