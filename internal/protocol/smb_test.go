package protocol

import "testing"

func TestNormalizeSMBShareURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{`\\172.168.2.207\images\`, "//172.168.2.207/images"},
		{"SMB://172.168.2.207/images/", "//172.168.2.207/images"},
		{"smb://files.local/share/sub/", "//files.local/share/sub"},
		{"//10.0.0.1/images", "//10.0.0.1/images"},
		{"///", ""},
	}
	for _, tc := range cases {
		if got := NormalizeSMBShareURL(tc.in); got != tc.want {
			t.Errorf("NormalizeSMBShareURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestValidateSMBConfig(t *testing.T) {
	if err := ValidateSMBConfig("", "", ""); err != nil {
		t.Fatalf("empty SMB config should be valid: %v", err)
	}
	if err := ValidateSMBConfig(`\\172.168.2.207\images\`, `LAB\deploy`, "Secret!1"); err != nil {
		t.Fatalf("valid SMB config rejected: %v", err)
	}
	if err := ValidateSMBConfig("not-a-share", "", ""); err == nil {
		t.Fatalf("expected invalid share URL without host/share to fail")
	}
	if err := ValidateSMBConfig("//10.0.0.1/images\n", "", ""); err == nil {
		t.Fatalf("expected control char in share URL to fail")
	}
	if err := ValidateSMBConfig("//10.0.0.1/images", "user\x00", ""); err == nil {
		t.Fatalf("expected NUL in username to fail")
	}
	if err := ValidateSMBConfig("//10.0.0.1/images", "user", "pass\r\n"); err == nil {
		t.Fatalf("expected CRLF in password to fail")
	}
}
