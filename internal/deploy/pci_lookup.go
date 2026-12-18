package deploy

import (
	"fmt"
	"strings"
)

var pciVendorNames = map[string]string{
	"10de": "NVIDIA",
	"8086": "Intel",
	"1002": "AMD",
	"1022": "AMD",
	"15ad": "VMware",
	"1234": "QEMU",
	"1af4": "VirtIO",
	"1b36": "QEMU/Red Hat",
	"80ee": "VirtualBox",
	"1a03": "ASPEED",
	"102b": "Matrox",
	"1414": "Microsoft Hyper-V",
}

// Compact lookup for common lab/desktop GPU PCI IDs so initramfs stays +0 bytes.
var knownPCIGPUs = map[string]string{
	// NVIDIA
	"10de:128b": "NVIDIA GeForce GT 710",
	"10de:1287": "NVIDIA GeForce GT 730",
	"10de:1380": "NVIDIA GeForce GTX 750 Ti",
	"10de:1381": "NVIDIA GeForce GTX 750",
	"10de:1d01": "NVIDIA GeForce GT 1030",
	"10de:1c81": "NVIDIA GeForce GTX 1050",
	"10de:1c82": "NVIDIA GeForce GTX 1050 Ti",
	"10de:1c02": "NVIDIA GeForce GTX 1060 3GB",
	"10de:1c03": "NVIDIA GeForce GTX 1060 6GB",
	"10de:1f82": "NVIDIA GeForce GTX 1650",
	"10de:2182": "NVIDIA GeForce GTX 1660 Ti",
	"10de:2184": "NVIDIA GeForce GTX 1660",
	"10de:21c4": "NVIDIA GeForce GTX 1660 SUPER",
	"10de:1f08": "NVIDIA GeForce RTX 2060",
	"10de:2507": "NVIDIA GeForce RTX 3050",
	"10de:2504": "NVIDIA GeForce RTX 3060",
	"10de:2489": "NVIDIA GeForce RTX 3060 Ti",
	"10de:2882": "NVIDIA GeForce RTX 4060",
	// Intel
	"8086:0102": "Intel HD Graphics 2000",
	"8086:0152": "Intel HD Graphics 2500",
	"8086:0162": "Intel HD Graphics 4000",
	"8086:0412": "Intel HD Graphics 4600",
	"8086:1912": "Intel HD Graphics 530",
	"8086:5912": "Intel HD Graphics 630",
	"8086:3e92": "Intel UHD Graphics 630",
	"8086:3e98": "Intel UHD Graphics 630",
	"8086:9bc8": "Intel UHD Graphics 630",
	"8086:9bc5": "Intel UHD Graphics 630",
	"8086:4c8b": "Intel UHD Graphics 730",
	"8086:4680": "Intel UHD Graphics 770",
	"8086:4692": "Intel UHD Graphics 730",
	"8086:a780": "Intel UHD Graphics 770",
	// AMD
	"1002:699f": "AMD Radeon RX 550",
	"1002:67df": "AMD Radeon RX 570/580",
	"1002:73ff": "AMD Radeon RX 6600",
	"1002:1636": "AMD Radeon Vega Graphics",
	"1002:1638": "AMD Radeon Vega Graphics",
	"1002:164e": "AMD Radeon Graphics",
	// Virtual GPUs
	"1234:1111": "QEMU Standard VGA",
	"1af4:1050": "VirtIO GPU",
	"1b36:0100": "QEMU QXL",
	"15ad:0405": "VMware SVGA II",
	"80ee:beef": "VirtualBox Graphics",
}

// ResolveGPUName resolves a PCI Vendor:Device hex pair into a human-readable GPU name.
func ResolveGPUName(vendorID, deviceID string) string {
	v := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(vendorID), "0x"))
	d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(deviceID), "0x"))
	if v == "" && d == "" {
		return ""
	}
	key := v + ":" + d
	if name, ok := knownPCIGPUs[key]; ok {
		return name
	}
	if vendor, ok := pciVendorNames[v]; ok {
		if d != "" {
			return fmt.Sprintf("%s GPU (%s:%s)", vendor, v, d)
		}
		return vendor + " GPU"
	}
	return fmt.Sprintf("PCI GPU (%s:%s)", v, d)
}
