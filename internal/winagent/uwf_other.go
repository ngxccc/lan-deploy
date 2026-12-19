//go:build !windows

package winagent

import (
	"context"
	"errors"
	"io"

	"lan-deploy/internal/contract"
)

func detectUWFState(osVersion string) string {
	return contract.UWFStateUnsupported
}

func applyUWFFreeze(_ context.Context, _ string, _ io.Writer) (string, bool, error) {
	return contract.UWFStateUnsupported, false, errors.New("UWF chỉ hỗ trợ trên Windows")
}

func applyUWFUnfreeze(_ context.Context, _ string, _ io.Writer) (string, bool, error) {
	return contract.UWFStateUnsupported, false, errors.New("UWF chỉ hỗ trợ trên Windows")
}
