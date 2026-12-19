package contract

import (
	"strings"
)

// HasItems reports whether at least one driver pack, NIC driver pack, online driver scan,
// BYOB tool, script/MSI installer, winget package, direct online installer, native built-in task,
// or DMI model rule is configured for Windows Post-Install.
func (p PostInstallConfig) HasItems() bool {
	if p.SkipOOBE ||
		p.OnlineDrivers ||
		p.InstallWinAgent ||
		strings.TrimSpace(p.NICDriverPack) != "" ||
		strings.TrimSpace(p.DriverPack) != "" ||
		strings.TrimSpace(p.DriverTool) != "" {
		return true
	}
	for _, s := range p.Scripts {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	for _, pkg := range p.WingetPackages {
		if strings.TrimSpace(pkg) != "" {
			return true
		}
	}
	for _, inst := range p.OnlineInstallers {
		if strings.TrimSpace(inst.Name) != "" || strings.TrimSpace(inst.URL) != "" {
			return true
		}
	}
	for _, taskID := range p.BuiltinTasks {
		if strings.TrimSpace(taskID) != "" {
			return true
		}
	}
	for _, rule := range p.DriverModelRules {
		if strings.TrimSpace(rule.ModelPattern) != "" || strings.TrimSpace(rule.DriverPack) != "" {
			return true
		}
	}
	if p.Office365 != nil && p.Office365.Enabled {
		return true
	}
	return false
}

// Normalize returns a canonical copy of the Post-Install configuration.
// If Enabled is true but no items are configured, Enabled is automatically
// cleared so saving general deployment settings is never blocked.
func (p PostInstallConfig) Normalize() PostInstallConfig {
	out := p
	if strings.TrimSpace(string(out.Hook)) == "" {
		out.Hook = PostInstallHookRunOnce
	}
	out.OOBEUsername = strings.TrimSpace(out.OOBEUsername)
	if p.Scripts != nil {
		out.Scripts = make([]string, len(p.Scripts))
		copy(out.Scripts, p.Scripts)
	}
	if p.WingetPackages != nil {
		out.WingetPackages = make([]string, len(p.WingetPackages))
		copy(out.WingetPackages, p.WingetPackages)
	}
	if p.OnlineInstallers != nil {
		out.OnlineInstallers = make([]OnlineInstaller, len(p.OnlineInstallers))
		for i, inst := range p.OnlineInstallers {
			out.OnlineInstallers[i] = OnlineInstaller{
				Name:       strings.TrimSpace(inst.Name),
				URL:        strings.TrimSpace(inst.URL),
				SilentArgs: strings.TrimSpace(inst.SilentArgs),
				SHA256:     strings.ToLower(strings.TrimSpace(inst.SHA256)),
			}
		}
	}
	if p.BuiltinTasks != nil {
		out.BuiltinTasks = make([]string, len(p.BuiltinTasks))
		copy(out.BuiltinTasks, p.BuiltinTasks)
	}
	if p.DriverModelRules != nil {
		out.DriverModelRules = make([]ModelDriverRule, len(p.DriverModelRules))
		copy(out.DriverModelRules, p.DriverModelRules)
	}
	if p.Office365 != nil {
		out.Office365 = NormalizeOffice365Config(p.Office365)
	}
	if out.Enabled && !out.HasItems() {
		out.Enabled = false
	}
	return out
}
