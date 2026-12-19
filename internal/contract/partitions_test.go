package contract

import "testing"

func TestValidateCustomPartitions(t *testing.T) {
	cases := []struct {
		name    string
		parts   []PartitionSpec
		wantErr bool
	}{
		{
			name:    "empty",
			parts:   nil,
			wantErr: true,
		},
		{
			name: "single fixed C",
			parts: []PartitionSpec{
				{Label: "Windows", SizeGB: 100},
			},
		},
		{
			name: "three partitions with trailing fill remaining",
			parts: []PartitionSpec{
				{Label: "Windows", SizeGB: 100},
				{Label: "Apps", SizeGB: 60},
				{Label: "Data", FillRemaining: true},
			},
		},
		{
			name: "four partitions max",
			parts: []PartitionSpec{
				{Label: "Windows", SizeGB: 80},
				{Label: "Apps", SizeGB: 40},
				{Label: "Games", SizeGB: 40},
				{Label: "Data", FillRemaining: true},
			},
		},
		{
			name: "five partitions exceeds MBR primary limit",
			parts: []PartitionSpec{
				{SizeGB: 50},
				{SizeGB: 20},
				{SizeGB: 20},
				{SizeGB: 20},
				{FillRemaining: true},
			},
			wantErr: true,
		},
		{
			name: "fill remaining not on last partition",
			parts: []PartitionSpec{
				{Label: "Windows", FillRemaining: true},
				{Label: "Data", SizeGB: 50},
			},
			wantErr: true,
		},
		{
			name: "two fill remaining partitions",
			parts: []PartitionSpec{
				{Label: "Windows", SizeGB: 80},
				{Label: "D", FillRemaining: true},
				{Label: "E", FillRemaining: true},
			},
			wantErr: true,
		},
		{
			name: "zero size on non-fill partition",
			parts: []PartitionSpec{
				{Label: "Windows", SizeGB: 0},
			},
			wantErr: true,
		},
		{
			name: "label too long",
			parts: []PartitionSpec{
				{Label: "123456789012345678901234567890123", SizeGB: 100},
			},
			wantErr: true,
		},
		{
			name: "label with control char",
			parts: []PartitionSpec{
				{Label: "Win\ndows", SizeGB: 100},
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCustomPartitions(tc.parts)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestNormalizeCustomPartitions(t *testing.T) {
	got := NormalizeCustomPartitions([]PartitionSpec{
		{Label: "  ", SizeGB: 100},
		{Label: " MyData ", SizeGB: 999, FillRemaining: true},
	})
	if len(got) != 2 {
		t.Fatalf("expected 2 partitions, got %d", len(got))
	}
	if got[0].Label != "Windows" || got[0].SizeGB != 100 || got[0].FillRemaining {
		t.Fatalf("unexpected part 0: %+v", got[0])
	}
	if got[1].Label != "MyData" || got[1].SizeGB != 0 || !got[1].FillRemaining {
		t.Fatalf("unexpected part 1: %+v", got[1])
	}
}

func TestValidateNetBIOSHostname(t *testing.T) {
	valid := []string{"", "PC-01", "LAB2-MAY09", "A", "123456789012345"}
	for _, name := range valid {
		if err := ValidateNetBIOSHostname(name); err != nil {
			t.Errorf("expected %q valid, got %v", name, err)
		}
	}
	invalid := []string{"-PC01", "PC01-", "PC_01", "PC 01", "MAY-TINH-PHONG-01", "MÁY-01"}
	for _, name := range invalid {
		if err := ValidateNetBIOSHostname(name); err == nil {
			t.Errorf("expected %q invalid, got nil", name)
		}
	}
}

func TestShortPairingCode(t *testing.T) {
	if got := ShortPairingCode("192.168.1.105", "aa:bb:cc:dd:ee:ff"); got != ".105" {
		t.Fatalf("got %q, want .105", got)
	}
	if got := ShortPairingCode("", "aa:bb:cc:dd:ee:ff"); got != "#EEFF" {
		t.Fatalf("got %q, want #EEFF", got)
	}
}
