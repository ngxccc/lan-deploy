package pxe

import "net"

// NetworkInterfaceInfo represents an active IPv4 network adapter suitable for PXE/HTTP binding.
type NetworkInterfaceInfo struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	CIDR string `json:"cidr"`
	MAC  string `json:"mac"`
}

// ListActiveIPv4Interfaces enumerates non-loopback UP network interfaces with IPv4 addresses.
func ListActiveIPv4Interfaces() ([]NetworkInterfaceInfo, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}

	out := make([]NetworkInterfaceInfo, 0)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			out = append(out, NetworkInterfaceInfo{
				Name: iface.Name,
				IP:   ip4.String(),
				CIDR: ipNet.String(),
				MAC:  iface.HardwareAddr.String(),
			})
		}
	}
	return out, nil
}
