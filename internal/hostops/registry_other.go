//go:build !windows

package hostops

import "fmt"

// GetRegistryDWORD is unsupported on non-Windows hosts.
func GetRegistryDWORD(rootKey, subKey, valueName string) (uint32, bool, error) {
	return 0, false, fmt.Errorf("registry read (%s\\%s\\%s) requires Windows", rootKey, subKey, valueName)
}

// SetRegistryDWORD is unsupported on non-Windows hosts.
func SetRegistryDWORD(rootKey, subKey, valueName string, _ uint32) error {
	return fmt.Errorf("registry write (%s\\%s\\%s) requires Windows", rootKey, subKey, valueName)
}

// SetRegistryString is only supported on Windows hosts.
func SetRegistryString(rootKey, subKey, valueName, value string) error {
	return fmt.Errorf("SetRegistryString is only supported on Windows (got %s\\%s\\%s)", rootKey, subKey, valueName)
}
