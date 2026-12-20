package imager

import (
	"strings"
)

// OEMDriver represents a single third-party driver package reported by `pnputil /enum-drivers`.
type OEMDriver struct {
	PublishedName string
	OriginalName  string
	ProviderName  string
	ClassName     string
	ClassGUID     string
	DriverVersion string
	SignerName    string
}

// DriverCleanOptions controls which OEM driver packages are eligible for removal.
type DriverCleanOptions struct {
	// KeepNet preserves Network adapter drivers (ClassName == "Net") when true.
	// Defaults to true so NIC drivers (VirtIO netkvm, Realtek, Intel) are not lost unintentionally.
	KeepNet bool
	// PurgeAllOEM removes all OEM drivers except hard-protected boot/storage classes.
	PurgeAllOEM bool
	// KeepPatterns is a list of case-insensitive substrings matched against PublishedName,
	// OriginalName, or ProviderName that must never be removed.
	KeepPatterns []string
}

// hardProtectedDriverClasses are boot-critical storage classes that must NEVER be deleted
// to prevent INACCESSIBLE_BOOT_DEVICE (0x7B) after capture/restore.
var hardProtectedDriverClasses = map[string]struct{}{
	"scsa":           {},
	"scsiadapter":    {},
	"hdc":            {},
	"diskdrive":      {},
	"volume":         {},
	"volumesnapshot": {},
	"storage":        {},
}

// safeRemovableDriverClasses are non-boot-critical device classes safe to strip before capture.
var safeRemovableDriverClasses = map[string]struct{}{
	"display":               {},
	"media":                 {},
	"audioendpoint":         {},
	"audioprocessingobject": {},
	"printer":               {},
	"printqueue":            {},
	"bluetooth":             {},
	"camera":                {},
	"image":                 {},
	"biometric":             {},
	"softwarecomponent":     {},
	"extension":             {},
	"monitor":               {},
	"hidclass":              {},
	"smartcard":             {},
	"wpd":                   {},
	"sensors":               {},
	"ports":                 {},
	"modem":                 {},
}

// ParsePNPUtilEnumDrivers parses the stdout of `pnputil /enum-drivers` into structured entries.
func ParsePNPUtilEnumDrivers(output string) []OEMDriver {
	var drivers []OEMDriver
	var cur *OEMDriver

	flush := func() {
		if cur != nil && cur.PublishedName != "" {
			drivers = append(drivers, *cur)
		}
		cur = nil
	}

	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			flush()
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := strings.TrimSpace(line[colon+1:])

		switch key {
		case "published name":
			flush()
			cur = &OEMDriver{PublishedName: val}
		case "original name":
			if cur != nil {
				cur.OriginalName = val
			}
		case "provider name":
			if cur != nil {
				cur.ProviderName = val
			}
		case "class name":
			if cur != nil {
				cur.ClassName = val
			}
		case "class guid":
			if cur != nil {
				cur.ClassGUID = val
			}
		case "driver version":
			if cur != nil {
				cur.DriverVersion = val
			}
		case "signer name":
			if cur != nil {
				cur.SignerName = val
			}
		}
	}
	flush()
	return drivers
}

// IsHardProtectedDriverClass reports whether a device class is boot/storage-critical.
func IsHardProtectedDriverClass(className string) bool {
	_, ok := hardProtectedDriverClasses[strings.ToLower(strings.TrimSpace(className))]
	return ok
}

// SelectDriversToRemove partitions enumerated OEM drivers into removable vs kept sets.
func SelectDriversToRemove(drivers []OEMDriver, opts DriverCleanOptions) (toRemove []OEMDriver, kept []OEMDriver) {
	patterns := make([]string, 0, len(opts.KeepPatterns))
	for _, p := range opts.KeepPatterns {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			patterns = append(patterns, p)
		}
	}

	for _, drv := range drivers {
		pub := strings.ToLower(strings.TrimSpace(drv.PublishedName))
		if !strings.HasPrefix(pub, "oem") || !strings.HasSuffix(pub, ".inf") {
			kept = append(kept, drv)
			continue
		}

		if IsHardProtectedDriverClass(drv.ClassName) {
			kept = append(kept, drv)
			continue
		}

		if matchesAnyPattern(drv, patterns) {
			kept = append(kept, drv)
			continue
		}

		cls := strings.ToLower(strings.TrimSpace(drv.ClassName))
		if cls == "net" {
			if opts.KeepNet {
				kept = append(kept, drv)
			} else {
				toRemove = append(toRemove, drv)
			}
			continue
		}

		if opts.PurgeAllOEM {
			toRemove = append(toRemove, drv)
			continue
		}

		if _, safe := safeRemovableDriverClasses[cls]; safe {
			toRemove = append(toRemove, drv)
		} else {
			kept = append(kept, drv)
		}
	}
	return toRemove, kept
}

func matchesAnyPattern(drv OEMDriver, lowerPatterns []string) bool {
	if len(lowerPatterns) == 0 {
		return false
	}
	haystack := strings.ToLower(drv.PublishedName + " " + drv.OriginalName + " " + drv.ProviderName + " " + drv.ClassName)
	for _, p := range lowerPatterns {
		if strings.Contains(haystack, p) {
			return true
		}
	}
	return false
}
