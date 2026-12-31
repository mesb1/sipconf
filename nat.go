package main

// Which address to advertise: local networks get a local one, everyone else the public one.

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

var localNets []netip.Prefix

func loadLocalNets(list, ip string) error {
	if ip != "" && net.ParseIP(ip).To4() == nil {
		return fmt.Errorf("bad -local-ip %q: expected an IPv4 address", ip)
	}
	for _, item := range strings.Split(list, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			item += "/32"
		}
		p, err := netip.ParsePrefix(item)
		if err != nil || !p.Addr().Is4() {
			return fmt.Errorf("bad -localnet entry %q: expected e.g. 192.168.1.0/24", item)
		}
		localNets = append(localNets, p.Masked())
	}
	return nil
}

// isLocal: the -localnet list if given, otherwise private addresses.
func isLocal(ip net.IP) bool {
	if len(localNets) == 0 || ip.IsLoopback() {
		return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
	}
	a, ok := netip.AddrFromSlice(ip.To4())
	for _, p := range localNets {
		if ok && p.Contains(a) {
			return true
		}
	}
	return false
}

// advertised returns the server IP to put into SIP headers and SDP for this peer.
func advertised(peer *net.UDPAddr) string {
	if (len(localNets) > 0 || *localAddr != "") && isLocal(peer.IP) {
		if *localAddr != "" {
			return *localAddr
		}
		return localIP(peer)
	}
	if *pubIP != "" {
		return *pubIP
	}
	return localIP(peer)
}
