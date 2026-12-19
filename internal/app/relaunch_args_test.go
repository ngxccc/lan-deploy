package app

import (
	"reflect"
	"testing"
)

func TestBuildRestartArgs(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{
			name: "empty args (double-click)",
			in:   nil,
			want: []string{"-no-browser"},
		},
		{
			name: "server subcommand with flags",
			in:   []string{"server", "-http-port", "9090", "-mode", "standalone"},
			want: []string{"server", "-http-port", "9090", "-mode", "standalone", "-no-browser"},
		},
		{
			name: "already has -no-browser",
			in:   []string{"-mode", "proxy", "-no-browser"},
			want: []string{"-mode", "proxy", "-no-browser"},
		},
		{
			name: "already has --no-browser=false",
			in:   []string{"server", "--no-browser=false"},
			want: []string{"server", "--no-browser=false"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := buildRestartArgs(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("buildRestartArgs(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestSuggestPoolForCIDR(t *testing.T) {
	tests := []struct {
		ip, cidr           string
		wantStart, wantEnd string
	}{
		{"192.168.1.10", "192.168.1.10/24", "192.168.1.50", "192.168.1.200"},
		{"10.0.5.1", "10.0.5.1/26", "10.0.5.10", "10.0.5.61"},
		{"172.16.0.1", "172.16.0.1/28", "172.16.0.2", "172.16.0.14"},
		{"192.168.50.5", "", "192.168.50.50", "192.168.50.200"},
	}
	for _, tc := range tests {
		s, e := suggestPoolForCIDR(tc.ip, tc.cidr)
		if s != tc.wantStart || e != tc.wantEnd {
			t.Fatalf("suggestPoolForCIDR(%q, %q) = (%q, %q), want (%q, %q)", tc.ip, tc.cidr, s, e, tc.wantStart, tc.wantEnd)
		}
	}
}
