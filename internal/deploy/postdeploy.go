package deploy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unicode/utf16"
)

// SyncRTC sets the Linux system clock to serverUnixTime and writes it to the hardware RTC
// through runner (defaulting to OSCommandRunner when nil).
func SyncRTC(ctx context.Context, runner CommandRunner, serverUnixTime int64) error {
	if serverUnixTime <= 0 {
		return fmt.Errorf("sync RTC: invalid server unix timestamp %d", serverUnixTime)
	}

	r := commandRunnerOrDefault(runner)
	dateArg := fmt.Sprintf("@%d", serverUnixTime)
	if _, err := r.Run(ctx, CommandSpec{Name: "date", Args: []string{"-s", dateArg}}); err != nil {
		return fmt.Errorf("date -s %s failed: %w", dateArg, err)
	}
	if _, err := r.Run(ctx, CommandSpec{Name: "hwclock", Args: []string{"--systohc", "--utc"}}); err != nil {
		return fmt.Errorf("hwclock --systohc --utc failed: %w", err)
	}
	return nil
}

// ValidateHostname checks that hostname is a valid Windows NetBIOS ComputerName:
// 1-15 ASCII characters, alphanumeric or hyphen, not starting or ending with a hyphen.
func ValidateHostname(hostname string) error {
	if len(hostname) < 1 || len(hostname) > 15 {
		return fmt.Errorf("invalid hostname %q: length must be between 1 and 15 characters", hostname)
	}
	if hostname[0] == '-' || hostname[len(hostname)-1] == '-' {
		return fmt.Errorf("invalid hostname %q: cannot start or end with a hyphen", hostname)
	}
	for i := 0; i < len(hostname); i++ {
		c := hostname[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '-' {
			return fmt.Errorf("invalid hostname %q: illegal character %q (allowed: A-Z, a-z, 0-9, '-')", hostname, c)
		}
	}
	return nil
}

// EncodeUTF16LE encodes a UTF-8 string into UTF-16 little-endian bytes (without trailing NUL).
func EncodeUTF16LE(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, len(u16)*2)
	for i, code := range u16 {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], code)
	}
	return out
}

func encodeRegHex1SZ(s string) string {
	raw := append(EncodeUTF16LE(s), 0x00, 0x00)
	parts := make([]string, len(raw))
	for i, b := range raw {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return "hex(1):" + strings.Join(parts, ",")
}

// GenerateHostnameRegFile produces a Windows Registry Editor 5.00 `.reg` file suitable
// for `hivexregedit --merge` against an offline Windows SYSTEM hive, updating:
//   - ControlSet001\Control\ComputerName\ComputerName (ComputerName)
//   - ControlSet001\Control\ComputerName\ActiveComputerName (ComputerName)
//   - ControlSet001\Services\Tcpip\Parameters (Hostname, NV Hostname)
func GenerateHostnameRegFile(hostname string) string {
	val := encodeRegHex1SZ(hostname)
	var sb strings.Builder
	sb.WriteString("Windows Registry Editor Version 5.00\r\n\r\n")

	sb.WriteString("[ControlSet001\\Control\\ComputerName\\ComputerName]\r\n")
	fmt.Fprintf(&sb, "\"ComputerName\"=%s\r\n\r\n", val)

	sb.WriteString("[ControlSet001\\Control\\ComputerName\\ActiveComputerName]\r\n")
	fmt.Fprintf(&sb, "\"ComputerName\"=%s\r\n\r\n", val)

	sb.WriteString("[ControlSet001\\Services\\Tcpip\\Parameters]\r\n")
	fmt.Fprintf(&sb, "\"Hostname\"=%s\r\n", val)
	fmt.Fprintf(&sb, "\"NV Hostname\"=%s\r\n", val)

	return sb.String()
}

func mergeOfflineRegHive(ctx context.Context, runner CommandRunner, opLabel, hiveLabel, hivePath, tmpPattern, regContent string) error {
	if strings.TrimSpace(hivePath) == "" {
		return fmt.Errorf("%s: %s hive path is required", opLabel, hiveLabel)
	}
	if _, err := os.Stat(hivePath); err != nil {
		return fmt.Errorf("%s: %s hive not accessible: %w", opLabel, hiveLabel, err)
	}

	tmpFile, err := os.CreateTemp("", tmpPattern)
	if err != nil {
		return fmt.Errorf("%s: create temp reg file: %w", opLabel, err)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmpFile.WriteString(regContent); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("%s: write temp reg file: %w", opLabel, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("%s: close temp reg file: %w", opLabel, err)
	}

	r := commandRunnerOrDefault(runner)
	spec := CommandSpec{
		Name: "hivexregedit",
		Args: []string{"--merge", hivePath, tmpPath},
	}
	if _, err := r.Run(ctx, spec); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("%s: hivexregedit not found in PATH: %w", opLabel, err)
		}
		return fmt.Errorf("%s: hivexregedit --merge failed: %w", opLabel, err)
	}
	return nil
}

// PatchOfflineHostname validates newHostname and merges the hostname updates into an
// offline Windows SYSTEM registry hive using `hivexregedit --merge`.
func PatchOfflineHostname(ctx context.Context, runner CommandRunner, systemHivePath string, newHostname string) error {
	if err := ValidateHostname(newHostname); err != nil {
		return err
	}
	return mergeOfflineRegHive(ctx, runner, "patch offline hostname", "SYSTEM", systemHivePath, "lan-deploy-hostname-*.reg", GenerateHostnameRegFile(newHostname))
}
