package contract

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// TestTypeScriptWireKeyParity ensures that core Go wire contract structs in
// internal/contract stay synchronized with webui/src/types/api.ts.
// Keeping webui/src/types/api.ts handwritten stays safe as long as CI catches
// any renamed or added Go JSON field that is missing from the TS interface.
func TestTypeScriptWireKeyParity(t *testing.T) {
	tsPath := filepath.Join("..", "..", "webui", "src", "types", "api.ts")
	raw, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", tsPath, err)
	}
	tsSource := string(raw)

	pairs := []struct {
		tsInterface string
		goType      reflect.Type
		ignoreKeys  map[string]bool
	}{
		{
			tsInterface: "ServerSnapshot",
			goType:      reflect.TypeOf(ServerSnapshot{}),
		},
		{
			tsInterface: "DeployConfig",
			goType:      reflect.TypeOf(DeployConfig{}),
			ignoreKeys:  map[string]bool{"admin_pin": true, "admin_pin_hash": true}, // write-only / redacted on HTTP
		},
		{
			tsInterface: "PostInstallConfig",
			goType:      reflect.TypeOf(PostInstallConfig{}),
		},
		{
			tsInterface: "Office365Config",
			goType:      reflect.TypeOf(Office365Config{}),
		},
		{
			tsInterface: "ClientStatus",
			goType:      reflect.TypeOf(ClientStatus{}),
		},
		{
			tsInterface: "WinAgentStatus",
			goType:      reflect.TypeOf(WinAgentStatus{}),
		},
		{
			tsInterface: "LANScanReport",
			goType:      reflect.TypeOf(LANScanReport{}),
		},
		{
			tsInterface: "LANScanHost",
			goType:      reflect.TypeOf(LANScanHost{}),
		},
		{
			tsInterface: "RuntimeNetworkStatus",
			goType:      reflect.TypeOf(RuntimeNetworkStatus{}),
		},
		{
			tsInterface: "ServerUpdateStatus",
			goType:      reflect.TypeOf(ServerUpdateStatus{}),
		},
	}

	for _, pair := range pairs {
		t.Run(pair.tsInterface, func(t *testing.T) {
			block := extractTSInterfaceBlock(t, tsSource, pair.tsInterface)
			tsKeys := extractTSKeys(block)
			goKeys := extractGoJSONKeys(pair.goType)

			for _, key := range goKeys {
				if pair.ignoreKeys[key] {
					continue
				}
				if !tsKeys[key] {
					t.Errorf("Go struct %s has JSON field %q missing from TS interface %s in webui/src/types/api.ts",
						pair.goType.Name(), key, pair.tsInterface)
				}
			}
		})
	}
}

func extractTSInterfaceBlock(t *testing.T, src, name string) string {
	t.Helper()
	header := "export interface " + name + " {"
	idx := strings.Index(src, header)
	if idx < 0 {
		t.Fatalf("TS interface %q not found in webui/src/types/api.ts", name)
	}
	rest := src[idx+len(header):]
	depth := 1
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return rest[:i]
			}
		}
	}
	t.Fatalf("unterminated TS interface %q", name)
	return ""
}

var tsKeyLineRe = regexp.MustCompile(`(?m)^\s*([a-zA-Z0-9_]+)\??\s*:`)

func extractTSKeys(block string) map[string]bool {
	out := make(map[string]bool)
	for _, m := range tsKeyLineRe.FindAllStringSubmatch(block, -1) {
		out[m[1]] = true
	}
	return out
}

func extractGoJSONKeys(rt reflect.Type) []string {
	var keys []string
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" || tag == "" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}
