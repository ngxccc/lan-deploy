//go:build !windows

package bcdgen

import "fmt"

func generateTemplates(_ string) error {
	return fmt.Errorf("bcdgen requires Windows (Administrator) with bcdedit.exe and System32\\Config\\BCD-Template")
}
