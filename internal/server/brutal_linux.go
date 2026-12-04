package server

import (
	"encoding/binary"
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// From tcp-brutal's brutal.h.
const tcpBrutalParams = 23301

// setBrutal switches the TCP connection under c to tcp-brutal at rate
// bytes/s, in the given group. It fails when the module is not loaded.
func setBrutal(c net.Conn, rate uint64, gain uint32, group uint64) error {
	for {
		w, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		c = w.NetConn()
	}
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return errors.ErrUnsupported
	}
	rc, err := tc.SyscallConn()
	if err != nil {
		return err
	}
	// struct brutal_params { u64 rate; u32 cwnd_gain; u64 group_id; }, packed.
	var p [20]byte
	binary.NativeEndian.PutUint64(p[0:], rate)
	binary.NativeEndian.PutUint32(p[8:], gain)
	binary.NativeEndian.PutUint64(p[12:], group)
	var serr error
	err = rc.Control(func(fd uintptr) {
		before, err := unix.GetsockoptString(int(fd), unix.IPPROTO_TCP, unix.TCP_CONGESTION)
		if err != nil {
			serr = err
			return
		}
		if before == "brutal" {
			// A brutalctl rule for this address already chose Brutal and
			// may lock it (EPERM); then the rule's rate applies.
			serr = unix.SetsockoptString(int(fd), unix.IPPROTO_TCP, tcpBrutalParams, string(p[:]))
			if errors.Is(serr, unix.EPERM) {
				serr = nil
			}
			return
		}
		if serr = unix.SetsockoptString(int(fd), unix.IPPROTO_TCP, unix.TCP_CONGESTION, "brutal"); serr != nil {
			return
		}
		serr = unix.SetsockoptString(int(fd), unix.IPPROTO_TCP, tcpBrutalParams, string(p[:]))
		if serr != nil {
			// Back to what it was rather than Brutal at its 1 Mbps start.
			_ = unix.SetsockoptString(int(fd), unix.IPPROTO_TCP, unix.TCP_CONGESTION, before)
		}
	})
	if err != nil {
		return err
	}
	return serr
}
