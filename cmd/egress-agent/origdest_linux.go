//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"unsafe"
)

// SO_ORIGINAL_DST and IP6T_SO_ORIGINAL_DST are both 80 on Linux. The getsockopt
// level differs by address family.
const soOriginalDst = 80

// originalDestination retrieves the destination of a TCP connection redirected
// by nftables OUTPUT NAT. It must be called on the accepted loopback socket.
func originalDestination(conn *net.TCPConn) (netip.AddrPort, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return netip.AddrPort{}, err
	}
	var result netip.AddrPort
	var sockErr error
	controlErr := raw.Control(func(fd uintptr) {
		var buf [128]byte
		levels := []int32{syscall.IPPROTO_IP, syscall.IPPROTO_IPV6}
		for _, level := range levels {
			length := uint32(len(buf))
			_, _, errno := syscall.Syscall6(
				syscall.SYS_GETSOCKOPT, fd, uintptr(level), uintptr(soOriginalDst),
				uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&length)), 0,
			)
			if errno != 0 {
				sockErr = errno
				continue
			}
			if length < 8 {
				sockErr = errors.New("short original destination structure")
				continue
			}
			family := binary.NativeEndian.Uint16(buf[0:2])
			port := binary.BigEndian.Uint16(buf[2:4])
			if port == 0 {
				sockErr = errors.New("original destination port is zero")
				continue
			}
			switch family {
			case syscall.AF_INET:
				if length < 8 {
					continue
				}
				var a [4]byte
				copy(a[:], buf[4:8])
				result = netip.AddrPortFrom(netip.AddrFrom4(a), port)
				return
			case syscall.AF_INET6:
				if length < 24 {
					sockErr = errors.New("short IPv6 original destination")
					continue
				}
				var a [16]byte
				copy(a[:], buf[8:24])
				result = netip.AddrPortFrom(netip.AddrFrom16(a), port)
				return
			default:
				sockErr = fmt.Errorf("unexpected original destination family %d", family)
			}
		}
	})
	if controlErr != nil {
		return netip.AddrPort{}, controlErr
	}
	if !result.IsValid() {
		if sockErr == nil {
			sockErr = errors.New("original destination unavailable")
		}
		return netip.AddrPort{}, sockErr
	}
	return result, nil
}
