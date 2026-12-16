//go:build !linux && !darwin

package agent

func freeBytesAt(path string) uint64 {
	return 0
}
