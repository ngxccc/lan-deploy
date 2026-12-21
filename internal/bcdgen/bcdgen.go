package bcdgen

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
)

var guidPattern = regexp.MustCompile(`\{[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\}`)

// Run parses bcdgen CLI flags and generates bcd_uefi.template and bcd_legacy.template.
func Run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("bcdgen", flag.ContinueOnError)
	if stderr != nil {
		fs.SetOutput(stderr)
	}
	outDir := fs.String("out", filepath.Join("bootassets", "bcd"), "Output directory for bcd_uefi.template and bcd_legacy.template")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_ = stdout
	return GenerateTemplates(*outDir)
}

// GenerateTemplates generates verified UEFI and Legacy BCD templates in outDir (Windows only).
func GenerateTemplates(outDir string) error {
	return generateTemplates(outDir)
}

func parseGUIDFromOutput(output string) (string, error) {
	m := guidPattern.FindString(output)
	if m == "" {
		return "", fmt.Errorf("failed to parse GUID from bcdedit output: %q", strings.TrimSpace(output))
	}
	return m, nil
}

func isBcdTempArtifactName(leaf, candidate string) bool {
	lLeaf := strings.ToLower(leaf)
	lCand := strings.ToLower(candidate)
	if !strings.HasPrefix(lCand, lLeaf) || lCand == lLeaf {
		return false
	}
	suffix := lCand[len(lLeaf):]
	return strings.HasPrefix(suffix, ".log") ||
		strings.Contains(suffix, ".tm") ||
		strings.HasSuffix(suffix, ".blf") ||
		strings.HasSuffix(suffix, ".regtrans-ms")
}
