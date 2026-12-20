//go:build !windows

package imager

import "fmt"

func newHostPrepDeps() (PrepDeps, error) {
	return nil, fmt.Errorf("prep-image is only supported on Windows")
}

func newHostCaptureDeps() (CaptureDeps, error) {
	return nil, fmt.Errorf("capture-wim is only supported on Windows / WinPE")
}
