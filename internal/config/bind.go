package config

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

// ValidateRunnerListen checks the Runner API address: a literal loopback IP
// and a port. Hostnames are refused so nothing can resolve to a LAN address.
func ValidateRunnerListen(addr string) error {
	ip, err := hostIP(addr)
	if err != nil {
		return fmt.Errorf("runner_listen: %w", err)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("runner_listen %q: the Runner API must listen on loopback only (127.0.0.1 or ::1)", addr)
	}
	return nil
}

// ValidateUIListen checks the UI address: a literal private, link-local or
// loopback IP. Wildcard and public addresses are refused (ADR 0003: bind to
// private interfaces only).
func ValidateUIListen(addr string) error {
	ip, err := hostIP(addr)
	if err != nil {
		return fmt.Errorf("ui_listen: %w", err)
	}
	if ip.IsUnspecified() {
		return fmt.Errorf("ui_listen %q: wildcard addresses are not allowed; name the private interface address", addr)
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return nil
	}
	return fmt.Errorf("ui_listen %q: not a private address; the Hub must not be reachable from the internet", addr)
}

func hostIP(addr string) (netip.Addr, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%q is not host:port: %w", addr, err)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return netip.Addr{}, fmt.Errorf("%q has an invalid port", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%q: host must be an IP address, not a name", addr)
	}
	return ip.Unmap(), nil
}

// AutoUIListen is the value of ui_listen meaning "pick the first private
// IPv4 address of this machine, else loopback".
const AutoUIListen = "auto"

// ResolveUIListen turns the configured ui_listen into a concrete address.
// ifaceAddrs are the machine's interface addresses (net.InterfaceAddrs).
func ResolveUIListen(configured string, ifaceAddrs []net.Addr) (string, error) {
	if configured != AutoUIListen {
		if err := ValidateUIListen(configured); err != nil {
			return "", err
		}
		return configured, nil
	}
	for _, a := range ifaceAddrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if ip.Is4() && ip.IsPrivate() {
			return net.JoinHostPort(ip.String(), "8443"), nil
		}
	}
	return "127.0.0.1:8443", nil
}
