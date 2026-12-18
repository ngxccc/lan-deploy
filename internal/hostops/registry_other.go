//go:build !windows

package hostops

import "fmt"

// SetRegistryDWORD is unsupported on non-Windows hosts.
func SetRegistryDWORD(rootKey, subKey, valueName string, _ uint32) error {
	return fmt.Errorf("registry write (%s\\%s\\%s) requires Windows", rootKey, subKey, valueName)
}
