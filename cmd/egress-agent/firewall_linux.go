//go:build linux

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
)

const firewallTable = "egress_agent"

// installFirewall installs only our own nftables table. It intercepts locally
// generated, new IPv4/IPv6 TCP connections and redirects them to the local
// transparent listeners. Inbound connections and replies to inbound connections
// are not new locally generated flows, so they are untouched by the redirect.
func installFirewall(v4Port, v6Port int, bypass []netip.Addr) error {
	_ = cleanupFirewall() // clear a stale table from a previous crash before adding
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(buildFirewallScript(v4Port, v6Port, bypass))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nftables setup failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func buildFirewallScript(v4Port, v6Port int, bypass []netip.Addr) string {
	var b strings.Builder
	b.WriteString("add table inet " + firewallTable + "\n")
	b.WriteString("add chain inet " + firewallTable + " output { type nat hook output priority dstnat; policy accept; }\n")
	b.WriteString("add rule inet " + firewallTable + " output ip daddr { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/4, 240.0.0.0/4 } return\n")
	b.WriteString("add rule inet " + firewallTable + " output ip6 daddr { ::/128, ::1/128, fc00::/7, fe80::/10, ff00::/8 } return\n")
	b.WriteString("add rule inet " + firewallTable + " output meta l4proto tcp tcp dport 22 return\n")

	seen := make(map[netip.Addr]bool)
	for _, ip := range bypass {
		if !ip.IsValid() {
			continue
		}
		if ip.Is4In6() {
			ip = ip.Unmap()
		}
		if seen[ip] {
			continue
		}
		seen[ip] = true
		if ip.Is4() {
			b.WriteString(fmt.Sprintf("add rule inet %s output ip daddr %s return\n", firewallTable, ip))
		} else {
			b.WriteString(fmt.Sprintf("add rule inet %s output ip6 daddr %s return\n", firewallTable, ip))
		}
	}
	if v4Port > 0 {
		b.WriteString(fmt.Sprintf("add rule inet %s output meta l4proto tcp ct state new meta nfproto ipv4 redirect to :%d\n", firewallTable, v4Port))
	}
	if v6Port > 0 {
		b.WriteString(fmt.Sprintf("add rule inet %s output meta l4proto tcp ct state new meta nfproto ipv6 redirect to :%d\n", firewallTable, v6Port))
	}
	return b.String()
}

func cleanupFirewall() error {
	cmd := exec.Command("nft", "delete", "table", "inet", firewallTable)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(string(out))
	if strings.Contains(msg, "No such file or directory") || strings.Contains(msg, "does not exist") {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("nft command not found")
	}
	return fmt.Errorf("nftables cleanup failed: %w: %s", err, msg)
}
