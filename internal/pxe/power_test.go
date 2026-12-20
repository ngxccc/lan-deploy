package pxe

import (
	"strings"
	"testing"
)

func TestBootMenusIncludeRebootAndShutdown(t *testing.T) {
	ipxe := GenerateIPXEScript("192.168.50.1", 8080, nil)
	for _, want := range []string{"item --key r reboot       Reboot", "item --key p poweroff     Shutdown", ":reboot\n", ":poweroff\n"} {
		if !strings.Contains(ipxe, want) {
			t.Errorf("iPXE script missing %q", want)
		}
	}

	grub := GenerateGRUBConfig("192.168.50.1", 8080, nil)
	for _, want := range []string{"menuentry 'Reboot' {\n    reboot\n}", "menuentry 'Shutdown' {\n    halt\n}"} {
		if !strings.Contains(grub, want) {
			t.Errorf("GRUB config missing %q", want)
		}
	}
}
