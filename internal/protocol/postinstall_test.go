package protocol

import "testing"

func TestPostInstallConfigHasItems(t *testing.T) {
	cases := []struct {
		name string
		cfg  PostInstallConfig
		want bool
	}{
		{name: "zero value", cfg: PostInstallConfig{}, want: false},
		{name: "whitespace only", cfg: PostInstallConfig{
			Enabled:       true,
			NICDriverPack: "  ",
			DriverPack:    "\t",
			DriverTool:    " ",
			Scripts:       []string{"", "  "},
			DriverModelRules: []ModelDriverRule{
				{ModelPattern: " ", DriverPack: ""},
			},
		}, want: false},
		{name: "nic driver pack", cfg: PostInstallConfig{NICDriverPack: "lan.zip"}, want: true},
		{name: "driver pack", cfg: PostInstallConfig{DriverPack: "AllDrivers"}, want: true},
		{name: "driver tool", cfg: PostInstallConfig{DriverTool: "SDIO"}, want: true},
		{name: "scripts", cfg: PostInstallConfig{Scripts: []string{"01.ps1"}}, want: true},
		{name: "model rules", cfg: PostInstallConfig{DriverModelRules: []ModelDriverRule{{ModelPattern: "HP 400", DriverPack: "hp"}}}, want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.HasItems(); got != tc.want {
				t.Fatalf("HasItems() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPostInstallConfigNormalize(t *testing.T) {
	// Enabled with no items -> auto-disabled, default hook applied.
	emptyEnabled := PostInstallConfig{
		Enabled:     true,
		RebootAfter: true,
	}.Normalize()
	if emptyEnabled.Enabled {
		t.Fatalf("expected Enabled=false when no items are selected")
	}
	if emptyEnabled.Hook != PostInstallHookRunOnce {
		t.Fatalf("Hook = %q, want %q", emptyEnabled.Hook, PostInstallHookRunOnce)
	}
	if !emptyEnabled.RebootAfter {
		t.Fatalf("expected RebootAfter to be preserved")
	}

	// Enabled with at least one item -> stays enabled and clones slices.
	origScripts := []string{"01.ps1"}
	origRules := []ModelDriverRule{{ModelPattern: "Dell", DriverPack: "dell-pack"}}
	withItems := PostInstallConfig{
		Enabled:          true,
		Hook:             PostInstallHookSetupComplete,
		Scripts:          origScripts,
		DriverModelRules: origRules,
	}.Normalize()
	if !withItems.Enabled {
		t.Fatalf("expected Enabled=true when items are present")
	}
	if withItems.Hook != PostInstallHookSetupComplete {
		t.Fatalf("Hook = %q, want %q", withItems.Hook, PostInstallHookSetupComplete)
	}
	origScripts[0] = "mutated.ps1"
	origRules[0].DriverPack = "mutated"
	if withItems.Scripts[0] != "01.ps1" || withItems.DriverModelRules[0].DriverPack != "dell-pack" {
		t.Fatalf("Normalize should clone slices instead of aliasing input")
	}
}
