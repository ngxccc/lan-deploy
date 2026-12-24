//go:build !windows

package postinstall

func defaultScheduleSelfCleanup(_ string) error {
	return nil
}
