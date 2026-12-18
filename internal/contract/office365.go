package contract

import (
	"encoding/xml"
	"fmt"
	"strings"
	"time"
)

const (
	Office365Subdir = "office365"

	RouteOffice365Download       = "/api/office365/download"
	RouteOffice365ConfigXML      = "/api/office365/config.xml"
	RouteOffice365InstallCmd     = "/office365/install.cmd"
	RouteSMBAutoSharePostInstall = "/api/smb/auto-share-postinstall"

	MinOffice365FreeBytesSMB  int64 = 6 << 30  // 6 GiB free on C: when installing directly from SMB
	MinOffice365FreeBytesHTTP int64 = 10 << 30 // 10 GiB free on C: when mirroring ~3 GiB via HTTP first
)

// Office365Config defines the full Office Deployment Tool (ODT) configuration
// shared between DeployConfig.PostInstall, PostInstallManifest, and Web UI.
type Office365Config struct {
	Enabled                 bool     `json:"enabled"`
	ProductID               string   `json:"product_id,omitempty"`
	ExtraProducts           []string `json:"extra_products,omitempty"`
	Arch                    string   `json:"arch,omitempty"`    // "64" or "32"
	Channel                 string   `json:"channel,omitempty"` // Current, MonthlyEnterprise, SemiAnnual, PerpetualVL2024, PerpetualVL2021, PerpetualVL2019
	Languages               []string `json:"languages,omitempty"`
	Apps                    []string `json:"apps,omitempty"` // included apps; omitted apps are emitted as <ExcludeApp>
	SharedComputerLicensing bool     `json:"shared_computer_licensing,omitempty"`
	RemoveMSI               bool     `json:"remove_msi"`
	UpdateEnabled           bool     `json:"update_enabled"`
	PinIconsToTaskbar       bool     `json:"pin_icons_to_taskbar,omitempty"`
	PIDKey                  string   `json:"pid_key,omitempty"`

	// Runtime-only SMB source credentials populated when dispatching to clients; never exposed in snapshots.
	SMBSourcePath string `json:"smb_source_path,omitempty"`
	SMBUsername   string `json:"smb_username,omitempty"`
	SMBPassword   string `json:"smb_password,omitempty"`
}

// Office365Status reports server-side ODT cache readiness, active download progress,
// and ready-to-use install script URLs for existing Windows machines.
type Office365Status struct {
	CacheDir          string     `json:"cache_dir,omitempty"`
	Ready             bool       `json:"ready"`
	HasSetupExe       bool       `json:"has_setup_exe"`
	HasOfficeData     bool       `json:"has_office_data"`
	FileCount         int        `json:"file_count"`
	TotalBytes        int64      `json:"total_bytes"`
	CanAutoDownload   bool       `json:"can_auto_download"`
	Downloading       bool       `json:"downloading"`
	DownloadStage     string     `json:"download_stage,omitempty"`
	DownloadError     string     `json:"download_error,omitempty"`
	LastUpdated       *time.Time `json:"last_updated,omitempty"`
	PostInstallSMBURL string     `json:"postinstall_smb_url,omitempty"`
	HTTPInstallCmdURL string     `json:"http_install_cmd_url,omitempty"`
	SMBInstallCmdURL  string     `json:"smb_install_cmd_url,omitempty"`
}

var (
	ValidOffice365Products = []string{
		"O365ProPlusRetail",
		"O365BusinessRetail",
		"ProPlus2024Volume",
		"Standard2024Volume",
		"ProPlus2021Volume",
		"Standard2021Volume",
		"ProPlus2019Volume",
	}

	ValidOffice365ExtraProducts = []string{
		"VisioProRetail",
		"VisioPro2024Volume",
		"VisioPro2021Volume",
		"ProjectProRetail",
		"ProjectPro2024Volume",
		"ProjectPro2021Volume",
	}

	ValidOffice365Channels = []string{
		"Current",
		"MonthlyEnterprise",
		"SemiAnnual",
		"PerpetualVL2024",
		"PerpetualVL2021",
		"PerpetualVL2019",
	}

	ValidOffice365Languages = []string{
		"en-us",
		"vi-vn",
		"ja-jp",
		"zh-cn",
		"ko-kr",
		"fr-fr",
	}

	ValidOffice365Apps = []string{
		"Word",
		"Excel",
		"PowerPoint",
		"Outlook",
		"Access",
		"Publisher",
		"OneNote",
		"Teams",
		"OneDrive",
		"Lync",
		"Bing",
		"Groove",
	}

	DefaultOffice365Apps = []string{"Word", "Excel", "PowerPoint"}
)

// DefaultOffice365Config returns safe defaults for lab deployments (M365 ProPlus 64-bit, W/E/P, RemoveMSI=true).
func DefaultOffice365Config() Office365Config {
	return Office365Config{
		Enabled:       false,
		ProductID:     "O365ProPlusRetail",
		Arch:          "64",
		Channel:       "Current",
		Languages:     []string{"en-us"},
		Apps:          append([]string(nil), DefaultOffice365Apps...),
		RemoveMSI:     true,
		UpdateEnabled: true,
	}
}

// DefaultOfficeChannelForProduct returns the standard Microsoft update channel for a given ProductID.
func DefaultOfficeChannelForProduct(productID string) string {
	switch productID {
	case "ProPlus2024Volume", "Standard2024Volume":
		return "PerpetualVL2024"
	case "ProPlus2021Volume", "Standard2021Volume":
		return "PerpetualVL2021"
	case "ProPlus2019Volume":
		return "PerpetualVL2019"
	default:
		return "Current"
	}
}

// NormalizeOffice365Config fills defaults and deduplicates list fields while preserving order.
func NormalizeOffice365Config(in *Office365Config) *Office365Config {
	if in == nil {
		return nil
	}
	out := *in
	out.ProductID = strings.TrimSpace(out.ProductID)
	if out.ProductID == "" {
		out.ProductID = "O365ProPlusRetail"
	}
	out.Arch = strings.TrimSpace(out.Arch)
	if out.Arch != "32" && out.Arch != "64" {
		out.Arch = "64"
	}
	out.Channel = strings.TrimSpace(out.Channel)
	if out.Channel == "" {
		out.Channel = DefaultOfficeChannelForProduct(out.ProductID)
	}
	out.PIDKey = strings.ToUpper(strings.TrimSpace(out.PIDKey))
	out.SMBSourcePath = strings.TrimSpace(out.SMBSourcePath)
	out.SMBUsername = strings.TrimSpace(out.SMBUsername)

	out.Languages = dedupLowerTrim(out.Languages)
	if len(out.Languages) == 0 {
		out.Languages = []string{"en-us"}
	}
	out.ExtraProducts = dedupTrim(out.ExtraProducts)
	out.Apps = dedupTrim(out.Apps)
	if len(out.Apps) == 0 {
		out.Apps = append([]string(nil), DefaultOffice365Apps...)
	}
	return &out
}

// ValidateOffice365Config verifies all ODT fields against strict allowlists so configuration.xml is always safe.
func ValidateOffice365Config(cfg *Office365Config) error {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	if rawArch := strings.TrimSpace(cfg.Arch); rawArch != "" && rawArch != "64" && rawArch != "32" {
		return fmt.Errorf("kiến trúc Office phải là 64 hoặc 32, nhận %q", rawArch)
	}
	norm := NormalizeOffice365Config(cfg)
	if !containsString(ValidOffice365Products, norm.ProductID) {
		return fmt.Errorf("gói Office không được hỗ trợ: %q", norm.ProductID)
	}
	if norm.Arch != "64" && norm.Arch != "32" {
		return fmt.Errorf("kiến trúc Office phải là 64 hoặc 32, nhận %q", norm.Arch)
	}
	if !containsString(ValidOffice365Channels, norm.Channel) {
		return fmt.Errorf("kênh cập nhật Office không hợp lệ: %q", norm.Channel)
	}
	if len(norm.Languages) == 0 {
		return fmt.Errorf("cần chọn ít nhất 1 ngôn ngữ cho Office")
	}
	for _, lang := range norm.Languages {
		if !containsString(ValidOffice365Languages, lang) {
			return fmt.Errorf("ngôn ngữ Office không hợp lệ: %q", lang)
		}
	}
	for _, extra := range norm.ExtraProducts {
		if !containsString(ValidOffice365ExtraProducts, extra) {
			return fmt.Errorf("sản phẩm Office cộng thêm không hợp lệ: %q", extra)
		}
	}
	if len(norm.Apps) == 0 {
		return fmt.Errorf("cần chọn ít nhất 1 ứng dụng Office để cài đặt")
	}
	for _, app := range norm.Apps {
		if !containsString(ValidOffice365Apps, app) {
			return fmt.Errorf("ứng dụng Office không hợp lệ: %q", app)
		}
	}
	if norm.PIDKey != "" {
		if len(norm.PIDKey) < 25 || len(norm.PIDKey) > 35 {
			return fmt.Errorf("PIDKey Office phải có định dạng 25 ký tự (XXXXX-XXXXX-XXXXX-XXXXX-XXXXX)")
		}
		for _, r := range norm.PIDKey {
			if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-') {
				return fmt.Errorf("PIDKey Office chỉ chấp nhận ký tự A-Z, 0-9 và dấu gạch ngang")
			}
		}
	}
	return nil
}

// Office365ExcludedApps returns the ordered list of ODT ExcludeApp IDs (all apps not selected).
func Office365ExcludedApps(cfg *Office365Config) []string {
	norm := NormalizeOffice365Config(cfg)
	if norm == nil {
		return nil
	}
	selected := make(map[string]bool, len(norm.Apps))
	for _, a := range norm.Apps {
		selected[a] = true
	}
	var excluded []string
	for _, a := range ValidOffice365Apps {
		if !selected[a] {
			excluded = append(excluded, a)
		}
	}
	return excluded
}

type odtXMLConfig struct {
	XMLName    xml.Name        `xml:"Configuration"`
	Add        odtXMLAdd       `xml:"Add"`
	RemoveMSI  *odtXMLEmpty    `xml:"RemoveMSI,omitempty"`
	Updates    odtXMLUpdates   `xml:"Updates"`
	Display    odtXMLDisplay   `xml:"Display"`
	Properties []odtXMLProp    `xml:"Property"`
}

type odtXMLAdd struct {
	OfficeClientEdition string          `xml:"OfficeClientEdition,attr"`
	Channel             string          `xml:"Channel,attr"`
	SourcePath          string          `xml:"SourcePath,attr,omitempty"`
	Products            []odtXMLProduct `xml:"Product"`
}

type odtXMLProduct struct {
	ID          string        `xml:"ID,attr"`
	PIDKey      string        `xml:"PIDKEY,attr,omitempty"`
	Languages   []odtXMLIDRef `xml:"Language"`
	ExcludeApps []odtXMLIDRef `xml:"ExcludeApp,omitempty"`
}

type odtXMLIDRef struct {
	ID string `xml:"ID,attr"`
}

type odtXMLEmpty struct{}

type odtXMLUpdates struct {
	Enabled string `xml:"Enabled,attr"`
}

type odtXMLDisplay struct {
	Level      string `xml:"Level,attr"`
	AcceptEULA string `xml:"AcceptEULA,attr"`
}

type odtXMLProp struct {
	Name  string `xml:"Name,attr"`
	Value string `xml:"Value,attr"`
}

// RenderOffice365ConfigXML produces a clean, valid Microsoft ODT configuration.xml.
// sourcePath may be a local directory (e.g. C:\ProgramData\LanDeploy\office365),
// a UNC SMB share path (e.g. \\192.168.1.10\postinstall\office365), or empty for ODT /download.
func RenderOffice365ConfigXML(cfg *Office365Config, sourcePath string) (string, error) {
	if cfg == nil {
		def := DefaultOffice365Config()
		def.Enabled = true
		cfg = &def
	}
	norm := NormalizeOffice365Config(cfg)
	checkCopy := *norm
	checkCopy.Enabled = true
	if err := ValidateOffice365Config(&checkCopy); err != nil {
		return "", err
	}

	langs := make([]odtXMLIDRef, 0, len(norm.Languages))
	for _, l := range norm.Languages {
		langs = append(langs, odtXMLIDRef{ID: l})
	}
	excluded := Office365ExcludedApps(norm)
	exRefs := make([]odtXMLIDRef, 0, len(excluded))
	for _, e := range excluded {
		exRefs = append(exRefs, odtXMLIDRef{ID: e})
	}

	products := make([]odtXMLProduct, 0, 1+len(norm.ExtraProducts))
	mainProd := odtXMLProduct{
		ID:          norm.ProductID,
		Languages:   langs,
		ExcludeApps: exRefs,
	}
	if norm.PIDKey != "" && strings.HasSuffix(norm.ProductID, "Volume") {
		mainProd.PIDKey = norm.PIDKey
	}
	products = append(products, mainProd)

	for _, extra := range norm.ExtraProducts {
		ep := odtXMLProduct{
			ID:        extra,
			Languages: langs,
		}
		if norm.PIDKey != "" && strings.HasSuffix(extra, "Volume") && !strings.HasSuffix(norm.ProductID, "Volume") {
			ep.PIDKey = norm.PIDKey
		}
		products = append(products, ep)
	}

	boolStr := func(v bool) string {
		if v {
			return "TRUE"
		}
		return "FALSE"
	}
	sclVal := "0"
	if norm.SharedComputerLicensing {
		sclVal = "1"
	}

	doc := odtXMLConfig{
		Add: odtXMLAdd{
			OfficeClientEdition: norm.Arch,
			Channel:             norm.Channel,
			SourcePath:          strings.TrimSpace(sourcePath),
			Products:            products,
		},
		Updates: odtXMLUpdates{Enabled: boolStr(norm.UpdateEnabled)},
		Display: odtXMLDisplay{Level: "None", AcceptEULA: "TRUE"},
		Properties: []odtXMLProp{
			{Name: "SharedComputerLicensing", Value: sclVal},
			{Name: "PinIconsToTaskbar", Value: boolStr(norm.PinIconsToTaskbar)},
			{Name: "FORCEAPPSHUTDOWN", Value: "TRUE"},
		},
	}
	if norm.RemoveMSI {
		doc.RemoveMSI = &odtXMLEmpty{}
	}

	raw, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func dedupTrim(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func dedupLowerTrim(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
