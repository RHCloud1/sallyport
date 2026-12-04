//go:build !linux

package server

import (
	"errors"
	"net"
)

func setBrutal(net.Conn, uint64, uint32, uint64) error { return errors.ErrUnsupported }
