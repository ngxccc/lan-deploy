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
