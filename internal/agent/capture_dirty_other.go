//go:build !linux

package agent

func tuneCaptureDirtyWriteback(ramBytes uint64) func() {
	return func() {}
}
