//go:build !linux

package main

import (
	"errors"
	"net"
	"net/netip"
)

func originalDestination(*net.TCPConn) (netip.AddrPort, error) {
	return netip.AddrPort{}, errors.New("transparent mode requires Linux; use --mode proxy on this platform")
}

func installFirewall(int, int, []netip.Addr) error {
	return errors.New("transparent mode requires Linux; use --mode proxy on this platform")
}

func cleanupFirewall() error { return nil }
