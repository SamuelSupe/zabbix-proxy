//go:build !linux

package main

import "net"

func verifyControlPeer(net.Conn, uint32) error { return nil }
