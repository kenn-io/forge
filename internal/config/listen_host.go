package config

import "net"

// LoopbackHostForBind gives local clients a concrete address for wildcard listeners.
// Specific listener addresses are preserved.
func LoopbackHostForBind(host string) string {
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsUnspecified() {
		return host
	}
	if ip.To4() != nil {
		return "127.0.0.1"
	}
	return "::1"
}

// IsInterfaceIP matches an exact address assigned to this machine, not its subnet.
func IsInterfaceIP(ip net.IP, interfaceAddrs func() ([]net.Addr, error)) bool {
	addrs, err := interfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		var interfaceIP net.IP
		switch value := addr.(type) {
		case *net.IPAddr:
			interfaceIP = value.IP
		case *net.IPNet:
			interfaceIP = value.IP
		}
		if interfaceIP != nil && interfaceIP.Equal(ip) {
			return true
		}
	}
	return false
}
