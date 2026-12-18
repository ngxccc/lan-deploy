//go:build !windows

package main

import "fmt"

func generateTemplates(_ string) error {
	return fmt.Errorf("cmd/bcdgen requires Windows (Administrator) with bcdedit.exe and System32\\Config\\BCD-Template")
}
