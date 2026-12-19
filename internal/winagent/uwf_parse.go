package winagent

import (
	"strings"

	"lan-deploy/internal/contract"
)

// ParseUWFEditionSupported reports whether the Windows OS edition string supports
// Microsoft Unified Write Filter (Enterprise, Education, IoT Enterprise / LTSC / LTSB).
func ParseUWFEditionSupported(osVersion string) bool {
	low := strings.ToLower(strings.TrimSpace(osVersion))
	if low == "" {
		return false
	}
	return strings.Contains(low, "enterprise") ||
		strings.Contains(low, "education") ||
		strings.Contains(low, "ltsc") ||
		strings.Contains(low, "ltsb") ||
		strings.Contains(low, "iot")
}

// ParseUWFGetConfig parses `uwfmgr.exe get-config` output into a normalized UWF state.
func ParseUWFGetConfig(output string) string {
	var curOn, nextOn *bool
	section := ""
	for _, raw := range strings.Split(output, "\n") {
		line := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(raw, "\r")))
		if line == "" {
			continue
		}
		if strings.Contains(line, "current session") {
			section = "current"
			continue
		}
		if strings.Contains(line, "next session") {
			section = "next"
			continue
		}
		if strings.HasPrefix(line, "filter state:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "filter state:"))
			isOn := strings.HasPrefix(val, "on") || strings.HasPrefix(val, "enabled")
			isOff := strings.HasPrefix(val, "off") || strings.HasPrefix(val, "disabled")
			if !isOn && !isOff {
				continue
			}
			b := isOn
			switch section {
			case "current":
				curOn = &b
			case "next":
				nextOn = &b
			}
		}
	}

	if curOn == nil && nextOn == nil {
		return contract.UWFStateUnknown
	}
	c := curOn != nil && *curOn
	n := c
	if nextOn != nil {
		n = *nextOn
	}
	switch {
	case c && n:
		return contract.UWFStateEnabled
	case c && !n:
		return contract.UWFStatePendingDisable
	case !c && n:
		return contract.UWFStatePendingEnable
	default:
		return contract.UWFStateDisabled
	}
}
