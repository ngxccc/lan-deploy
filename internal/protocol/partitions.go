package protocol

import (
	"fmt"
	"net"
	"strings"
)

const (
	MaxCustomPartitions       = 4
	MaxPartitionLabelBytes    = 32
	MinCustomPartitionSizeGiB = 1
	MaxMachineLabelRunes      = 64
	MaxMachineNotesRunes      = 256
)

var defaultPartitionLabels = []string{"Windows", "Data", "Apps", "Backup"}

// PartitionLetter returns the deterministic Windows drive letter (C, D, E, F) for a 0-based partition index.
func PartitionLetter(idx int) string {
	if idx < 0 || idx >= MaxCustomPartitions {
		return ""
	}
	return string(rune('C' + idx))
}

// DefaultPartitionLabel returns the default NTFS volume label for a 0-based partition index.
func DefaultPartitionLabel(idx int) string {
	if idx >= 0 && idx < len(defaultPartitionLabels) {
		return defaultPartitionLabels[idx]
	}
	return fmt.Sprintf("Vol%d", idx+1)
}

// CloneCustomPartitions returns a defensive copy of a PartitionSpec slice.
func CloneCustomPartitions(parts []PartitionSpec) []PartitionSpec {
	if len(parts) == 0 {
		return nil
	}
	out := make([]PartitionSpec, len(parts))
	copy(out, parts)
	return out
}

// CloneLayoutOverride returns a deep copy of a ClientLayoutOverride pointer.
func CloneLayoutOverride(ov *ClientLayoutOverride) *ClientLayoutOverride {
	if ov == nil {
		return nil
	}
	cp := *ov
	cp.CustomPartitions = CloneCustomPartitions(ov.CustomPartitions)
	return &cp
}

// NormalizeCustomPartitions trims labels, fills sensible default labels, and zeroes SizeGB on FillRemaining rows.
func NormalizeCustomPartitions(parts []PartitionSpec) []PartitionSpec {
	if len(parts) == 0 {
		return nil
	}
	out := make([]PartitionSpec, len(parts))
	for i, p := range parts {
		label := strings.TrimSpace(p.Label)
		if label == "" {
			label = DefaultPartitionLabel(i)
		}
		sizeGB := p.SizeGB
		if p.FillRemaining {
			sizeGB = 0
		}
		out[i] = PartitionSpec{
			Label:         label,
			SizeGB:        sizeGB,
			FillRemaining: p.FillRemaining,
		}
	}
	return out
}

// ValidateCustomPartitions validates 1..4 partition specs for both UEFI GPT and Legacy BIOS MBR compatibility.
func ValidateCustomPartitions(parts []PartitionSpec) error {
	if len(parts) == 0 {
		return fmt.Errorf("chế độ chia phân vùng tùy chỉnh cần ít nhất 1 phân vùng (C:)")
	}
	if len(parts) > MaxCustomPartitions {
		return fmt.Errorf("chỉ hỗ trợ tối đa %d phân vùng (C:, D:, E:, F:) để tương thích cả UEFI GPT và Legacy MBR", MaxCustomPartitions)
	}

	fillCount := 0
	for i, p := range parts {
		letter := PartitionLetter(i)
		label := strings.TrimSpace(p.Label)
		if len(label) > MaxPartitionLabelBytes {
			return fmt.Errorf("nhãn phân vùng %s: vượt quá %d ký tự", letter, MaxPartitionLabelBytes)
		}
		for _, r := range label {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("nhãn phân vùng %s: chứa ký tự điều khiển không hợp lệ", letter)
			}
		}
		if p.FillRemaining {
			fillCount++
			if fillCount > 1 {
				return fmt.Errorf("chỉ được chọn tối đa 1 phân vùng ở chế độ \"Phần còn lại\"")
			}
			if i != len(parts)-1 {
				return fmt.Errorf("chế độ \"Phần còn lại\" chỉ áp dụng cho phân vùng cuối cùng (%s:)", PartitionLetter(len(parts)-1))
			}
		} else {
			if p.SizeGB < MinCustomPartitionSizeGiB {
				return fmt.Errorf("dung lượng phân vùng %s: phải từ %d GiB trở lên", letter, MinCustomPartitionSizeGiB)
			}
		}
	}
	return nil
}

// ValidateLayoutOverride validates a per-client partition layout override.
func ValidateLayoutOverride(ov *ClientLayoutOverride) error {
	if ov == nil {
		return nil
	}
	switch ov.LayoutMode {
	case LayoutSplitCD, LayoutFullC:
		if ov.LayoutMode == LayoutSplitCD && ov.CSizeGB < 0 {
			return fmt.Errorf("dung lượng ổ C: không hợp lệ (%d GiB)", ov.CSizeGB)
		}
		return nil
	case LayoutCustom:
		return ValidateCustomPartitions(ov.CustomPartitions)
	default:
		return fmt.Errorf("chế độ chia ổ đĩa không hợp lệ: %s", ov.LayoutMode)
	}
}

// ValidateNetBIOSHostname validates a Windows ComputerName (1..15 ASCII letters, digits, or hyphen; no leading/trailing hyphen).
func ValidateNetBIOSHostname(name string) error {
	s := strings.TrimSpace(name)
	if s == "" {
		return nil
	}
	if len(s) > 15 {
		return fmt.Errorf("hostname Windows tối đa 15 ký tự (hiện tại %d)", len(s))
	}
	if s[0] == '-' || s[len(s)-1] == '-' {
		return fmt.Errorf("hostname Windows không được bắt đầu hoặc kết thúc bằng dấu '-'")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-'
		if !ok {
			return fmt.Errorf("hostname Windows chỉ chấp nhận chữ cái không dấu, số và dấu '-' (không hợp lệ: %q)", s)
		}
	}
	return nil
}

// CanonicalMAC normalizes a MAC address string to lowercase hyphen-separated format (aa-bb-cc-dd-ee-ff).
func CanonicalMAC(mac string) string {
	cleaned := strings.ToLower(strings.TrimSpace(mac))
	cleaned = strings.ReplaceAll(cleaned, ":", "-")
	return cleaned
}

// ShortPairingCode returns a compact pairing identifier shown identically on the PXE client console
// and the Web UI client list: ".<last-ipv4-octet>" when IPv4 is available, otherwise last 4 MAC hex chars.
func ShortPairingCode(ipStr, mac string) string {
	if parsed := net.ParseIP(strings.TrimSpace(ipStr)); parsed != nil {
		if v4 := parsed.To4(); v4 != nil {
			return fmt.Sprintf(".%d", v4[3])
		}
	}
	var hexOnly strings.Builder
	for _, r := range strings.ToUpper(mac) {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'F') {
			hexOnly.WriteRune(r)
		}
	}
	s := hexOnly.String()
	if len(s) >= 4 {
		return "#" + s[len(s)-4:]
	}
	if s != "" {
		return "#" + s
	}
	return ""
}
