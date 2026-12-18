//go:build !linux && !windows

package netdiag

import (
	"net"

	"lan-deploy/internal/protocol"
)

func probeOSNIC(_ *net.Interface, _ *protocol.ServerNetworkInfo) {}
