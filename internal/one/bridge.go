package one

import (
	"errors"
	"fmt"
	"metalfleet/provider"
)

// The two built-in drivers use the same stable SSH port / guest address pairs.
func selectBridgeNetwork(host, prefix string, reserved []provider.Network, available func(int) bool) (provider.Network, error) {
	ports := map[int]bool{}
	ips := map[string]bool{}
	for _, n := range reserved {
		ports[n.SSHPort], ips[n.IP] = true, true
	}
	for port := 2201; port <= 2299; port++ {
		ip := fmt.Sprintf("%s.%d", prefix, port-2100)
		if ports[port] || ips[ip] || (available != nil && !available(port)) {
			continue
		}
		return provider.Network{IP: ip, SSHHost: host, SSHPort: port}, nil
	}
	return provider.Network{}, errors.New("no free SSH port / guest IP pair")
}
