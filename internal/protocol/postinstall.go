package protocol

import "strings"

// HasItems reports whether at least one driver pack, NIC driver pack, BYOB tool,
// script/MSI installer, native built-in task, or DMI model rule is configured for Windows Post-Install.
func (p PostInstallConfig) HasItems() bool {
	if strings.TrimSpace(p.NICDriverPack) != "" ||
		strings.TrimSpace(p.DriverPack) != "" ||
		strings.TrimSpace(p.DriverTool) != "" {
		return true
	}
	for _, s := range p.Scripts {
		if strings.TrimSpace(s) != "" {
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
	if p.Scripts != nil {
		out.Scripts = make([]string, len(p.Scripts))
		copy(out.Scripts, p.Scripts)
	}
	if p.BuiltinTasks != nil {
		out.BuiltinTasks = make([]string, len(p.BuiltinTasks))
		copy(out.BuiltinTasks, p.BuiltinTasks)
	}
	if p.DriverModelRules != nil {
		out.DriverModelRules = make([]ModelDriverRule, len(p.DriverModelRules))
		copy(out.DriverModelRules, p.DriverModelRules)
	}
	if out.Enabled && !out.HasItems() {
		out.Enabled = false
	}
	return out
}
