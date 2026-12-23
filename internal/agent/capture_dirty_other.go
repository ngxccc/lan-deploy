//go:build !linux

package agent

func linuxMemInfoBytes() (totalBytes, availableBytes uint64) {
	return 0, 0
}

func tuneCaptureDirtyWriteback(_ uint64) func() {
	return func() {}
}
