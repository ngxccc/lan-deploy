//go:build !linux && !windows

package netdiag

import (
	"net"

	"lan-deploy/internal/contract"
)

func probeOSNIC(_ *net.Interface, _ *contract.ServerNetworkInfo) {}
