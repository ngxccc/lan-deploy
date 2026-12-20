package contract

import "testing"

func TestCaptureOutputExt(t *testing.T) {
	cases := map[string]string{
		"win11.wim":      ".wim",
		"win11.ESD":      ".esd",
		"lab.tbi":        ".tbi",
		"disk.img.zst":   ".img.zst",
		"DISK.IMG.ZST":   ".img.zst",
		"sda2.partclone": ".partclone",
		"plainname":      "",
	}
	for in, want := range cases {
		if got := CaptureOutputExt(in); got != want {
			t.Errorf("CaptureOutputExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateCaptureOutputName(t *testing.T) {
	if got, err := ValidateCaptureOutputName("golden"); err != nil || got != "golden.wim" {
		t.Fatalf("expected golden.wim, got (%q, %v)", got, err)
	}
	if got, err := ValidateCaptureOutputName("win11.img.zst"); err != nil || got != "win11.img.zst" {
		t.Fatalf("expected win11.img.zst, got (%q, %v)", got, err)
	}
	for _, bad := range []string{"", "   ", "../evil.wim", "sub/file.wim", "bad.iso"} {
		if _, err := ValidateCaptureOutputName(bad); err == nil {
			t.Errorf("expected error for %q, got nil", bad)
		}
	}
}

func TestValidateCaptureEngineOutput(t *testing.T) {
	eng, name, err := ValidateCaptureEngineOutput("", "room1.img.zst", false)
	if err != nil || eng != EnginePartclone || name != "room1.img.zst" {
		t.Fatalf("auto partclone failed: (%q, %q, %v)", eng, name, err)
	}
	eng, name, err = ValidateCaptureEngineOutput(EnginePartclone, "room1", false)
	if err != nil || eng != EnginePartclone || name != "room1.img.zst" {
		t.Fatalf("default partclone ext failed: (%q, %q, %v)", eng, name, err)
	}
	if _, _, err := ValidateCaptureEngineOutput(EngineTeraByte, "lab.tbi", false); err == nil {
		t.Fatal("expected error when terabyte plugin unavailable")
	}
	eng, name, err = ValidateCaptureEngineOutput(EngineTeraByte, "lab", true)
	if err != nil || eng != EngineTeraByte || name != "lab.tbi" {
		t.Fatalf("terabyte default ext failed: (%q, %q, %v)", eng, name, err)
	}
	if _, _, err := ValidateCaptureEngineOutput(EngineWimlib, "bad.tbi", true); err == nil {
		t.Fatal("expected mismatch error for wimlib + .tbi")
	}
}

func TestNormalizeCaptureCompression(t *testing.T) {
	cases := map[string]string{
		"xpress": "fast",
		"FAST":   "fast",
		"lzms":   "max",
		"max":    "max",
		"none":   "none",
		"":       "std",
		"lzx":    "std",
	}
	for in, want := range cases {
		if got := NormalizeCaptureCompression(in); got != want {
			t.Errorf("NormalizeCaptureCompression(%q) = %q, want %q", in, got, want)
		}
	}
}
