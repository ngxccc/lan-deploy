package winagent

import (
	"testing"

	"lan-deploy/internal/contract"
)

func TestParseUWFEditionSupported(t *testing.T) {
	cases := []struct {
		osVer string
		want  bool
	}{
		{"Microsoft Windows 10 Pro", false},
		{"Microsoft Windows 11 Home", false},
		{"", false},
		{"Microsoft Windows 10 Enterprise LTSC", true},
		{"Microsoft Windows 11 IoT Enterprise LTSC", true},
		{"Microsoft Windows 10 Education", true},
		{"Windows 11 Enterprise", true},
	}
	for _, tc := range cases {
		if got := ParseUWFEditionSupported(tc.osVer); got != tc.want {
			t.Errorf("ParseUWFEditionSupported(%q) = %v, want %v", tc.osVer, got, tc.want)
		}
	}
}

func TestParseUWFGetConfig(t *testing.T) {
	enabledOut := `Unified Write Filter Configuration Utility version 10.0.19041
Current Session Settings
FILTER SETTINGS
    Filter state:   ON

Next Session Settings
FILTER SETTINGS
    Filter state:   ON
`
	if got := ParseUWFGetConfig(enabledOut); got != contract.UWFStateEnabled {
		t.Fatalf("expected enabled, got %q", got)
	}

	pendingEnableOut := `Current Session Settings
    Filter state: OFF
Next Session Settings
    Filter state: ON
`
	if got := ParseUWFGetConfig(pendingEnableOut); got != contract.UWFStatePendingEnable {
		t.Fatalf("expected pending_enable, got %q", got)
	}

	pendingDisableOut := `Current Session Settings
    Filter state: ON
Next Session Settings
    Filter state: OFF
`
	if got := ParseUWFGetConfig(pendingDisableOut); got != contract.UWFStatePendingDisable {
		t.Fatalf("expected pending_disable, got %q", got)
	}

	disabledOut := `Current Session Settings
    Filter state: OFF
Next Session Settings
    Filter state: OFF
`
	if got := ParseUWFGetConfig(disabledOut); got != contract.UWFStateDisabled {
		t.Fatalf("expected disabled, got %q", got)
	}
}
