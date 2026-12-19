//go:build linux

package netdiag

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"lan-deploy/internal/contract"
)

func probeOSNIC(iface *net.Interface, info *contract.ServerNetworkInfo) {
	if info == nil {
		return
	}
	name := strings.TrimSpace(info.InterfaceName)
	if name == "" && iface != nil {
		name = iface.Name
	}
	if name == "" {
		return
	}
	ProbeLinuxSysClassNet("/sys/class/net", name, info)
}

// ProbeLinuxSysClassNet populates NIC link/error metrics from a Linux sysfs /sys/class/net directory.
func ProbeLinuxSysClassNet(sysClassNetDir, ifaceName string, info *contract.ServerNetworkInfo) {
	if info == nil || strings.TrimSpace(ifaceName) == "" {
		return
	}
	nicDir := filepath.Join(sysClassNetDir, strings.TrimSpace(ifaceName))
	if _, err := os.Stat(nicDir); err != nil {
		return
	}

	if speedStr := readSysTrimmed(filepath.Join(nicDir, "speed")); speedStr != "" {
		if spd, err := strconv.Atoi(speedStr); err == nil && spd > 0 {
			info.SpeedMbps = spd
		}
	}
	if dup := strings.ToLower(readSysTrimmed(filepath.Join(nicDir, "duplex"))); dup == "full" || dup == "half" {
		info.Duplex = dup
	}
	if mtuStr := readSysTrimmed(filepath.Join(nicDir, "mtu")); mtuStr != "" {
		if mtu, err := strconv.Atoi(mtuStr); err == nil && mtu > 0 {
			info.MTU = mtu
		}
	}
	if oper := strings.ToLower(readSysTrimmed(filepath.Join(nicDir, "operstate"))); oper != "" {
		info.LinkUp = oper == "up" || oper == "unknown"
	}
	if driverLink, err := filepath.EvalSymlinks(filepath.Join(nicDir, "device", "driver")); err == nil && driverLink != "" {
		info.Driver = filepath.Base(driverLink)
	}
	if st, err := os.Stat(filepath.Join(nicDir, "wireless")); err == nil && st.IsDir() {
		info.IsWireless = true
	}

	statsDir := filepath.Join(nicDir, "statistics")
	info.RXErrors = readSysUint64(filepath.Join(statsDir, "rx_errors"))
	info.TXErrors = readSysUint64(filepath.Join(statsDir, "tx_errors"))
	info.RXDropped = readSysUint64(filepath.Join(statsDir, "rx_dropped"))
	info.TXDropped = readSysUint64(filepath.Join(statsDir, "tx_dropped"))
}

func readSysTrimmed(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readSysUint64(path string) uint64 {
	s := readSysTrimmed(path)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return v
}
