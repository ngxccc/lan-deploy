package pxe

import (
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"

	"lan-deploy/internal/contract"
)

// ClientArch represents the PXE Client System Architecture Type (DHCP Option 93, RFC 4578).
type ClientArch uint16

const (
	ArchBIOSLegacy ClientArch = 0x0000
	ArchUEFI64     ClientArch = 0x0007
	ArchUEFIBCS    ClientArch = 0x0009
	ArchUEFIHTTP64 ClientArch = 0x0010
)

// String returns a human-readable label for the client architecture.
func (a ClientArch) String() string {
	switch a {
	case ArchBIOSLegacy:
		return "BIOS-x86"
	case ArchUEFI64:
		return "UEFI-x64"
	case ArchUEFIBCS:
		return "UEFI-BC-x64"
	case ArchUEFIHTTP64:
		return "UEFI-HTTP-x64"
	default:
		return fmt.Sprintf("Unknown(0x%04x)", uint16(a))
	}
}

// DetectClientArch parses DHCP Option 93 (Client System Architecture Type)
// and returns the detected ClientArch, defaulting to ArchBIOSLegacy when
// the option is absent or shorter than 2 bytes.
func DetectClientArch(option93 []byte) ClientArch {
	if len(option93) < 2 {
		return ArchBIOSLegacy
	}
	return ClientArch(binary.BigEndian.Uint16(option93[:2]))
}

// SelectBootFile chooses the appropriate network boot filename or URL based on
// client firmware architecture and whether the request originates from iPXE.
func SelectBootFile(arch ClientArch, isIPXE bool, serverIP string, httpPort int) string {
	if isIPXE {
		return fmt.Sprintf("http://%s:%d/boot/boot.ipxe", serverIP, httpPort)
	}
	switch arch {
	case ArchUEFI64, ArchUEFIBCS:
		return "shimx64.efi"
	case ArchUEFIHTTP64:
		return fmt.Sprintf("http://%s:%d%spxe/shimx64.efi", serverIP, httpPort, contract.RouteBootAssetsPrefix)
	default:
		return "undionly.kpxe"
	}
}

// GenerateIPXEScript generates an iPXE boot script with a 5-second interactive menu
// defaulting to the Linux Deploy Agent, optional WinPE ISO entries, and a local disk fallback.
func GenerateIPXEScript(serverIP string, httpPort int, winpeISOs []string) string {
	baseURL := fmt.Sprintf("http://%s:%d", serverIP, httpPort)

	var b strings.Builder
	b.WriteString("#!ipxe\n\n")
	b.WriteString("set menu-timeout 5000\n")
	b.WriteString("set menu-default linux-deploy\n\n")

	b.WriteString(":start\n")
	b.WriteString(fmt.Sprintf("menu LAN Deploy PXE Boot Menu (%s)\n", serverIP))
	b.WriteString("item --gap --             ------------------------- Deployment -------------------------\n")
	b.WriteString("item --key l linux-deploy Linux Deploy Agent (Default)\n")
	b.WriteString("item --key c linux-capture Capture Windows Image\n")

	if len(winpeISOs) > 0 {
		b.WriteString("item --gap --             ------------------------- WinPE Tools ------------------------\n")
		for i, iso := range winpeISOs {
			cleanName := strings.TrimSpace(iso)
			if cleanName == "" {
				continue
			}
			b.WriteString(fmt.Sprintf("item winpe-%d              WinPE ISO: %s\n", i, cleanName))
		}
	}

	b.WriteString("item --gap --             ------------------------- System -----------------------------\n")
	b.WriteString("item --key d local        Boot Local Disk\n")
	b.WriteString("item --key r reboot       Reboot\n")
	b.WriteString("item --key p poweroff     Shutdown\n")
	b.WriteString("item --key s shell        iPXE Shell\n")
	b.WriteString("choose --timeout ${menu-timeout} --default ${menu-default} selected || goto linux-deploy\n")
	b.WriteString("goto ${selected}\n\n")

	b.WriteString(":linux-deploy\n")
	b.WriteString("imgfree\n")
	b.WriteString("echo Booting Linux Deploy Agent...\n")
	b.WriteString(fmt.Sprintf("kernel %s%slinux/vmlinuz server=%s quiet console=ttyS0 console=tty0 initrd=initramfs.cpio.zst\n", baseURL, contract.RouteBootAssetsPrefix, baseURL))
	b.WriteString(fmt.Sprintf("initrd --name initramfs.cpio.zst %s%slinux/initramfs.cpio.zst\n", baseURL, contract.RouteBootAssetsPrefix))
	b.WriteString("boot || goto failed\n\n")

	b.WriteString(":linux-capture\n")
	b.WriteString("imgfree\n")
	b.WriteString("echo Booting Linux Capture Agent (Protected WIM Capture Mode)...\n")
	b.WriteString(fmt.Sprintf("kernel %s%slinux/vmlinuz server=%s lan_mode=capture quiet console=ttyS0 console=tty0 initrd=initramfs.cpio.zst\n", baseURL, contract.RouteBootAssetsPrefix, baseURL))
	b.WriteString(fmt.Sprintf("initrd --name initramfs.cpio.zst %s%slinux/initramfs.cpio.zst\n", baseURL, contract.RouteBootAssetsPrefix))
	b.WriteString("boot || goto failed\n\n")

	for i, iso := range winpeISOs {
		cleanName := strings.TrimSpace(iso)
		if cleanName == "" {
			continue
		}
		escaped := escapeURLPath(cleanName)
		chainURL := fmt.Sprintf("%s%s%s/boot.ipxe?platform=${platform}", baseURL, contract.RouteBootWinPEISOPrefix, escaped)

		b.WriteString(fmt.Sprintf(":winpe-%d\n", i))
		b.WriteString(fmt.Sprintf("echo Booting WinPE ISO (%s) via wimboot (${platform})...\n", cleanName))
		b.WriteString(fmt.Sprintf("chain %s || goto failed\n\n", chainURL))
	}

	b.WriteString(":local\n")
	b.WriteString("echo Booting from local disk...\n")
	b.WriteString("sanboot --no-describe --drive 0x80 || exit 1\n\n")

	b.WriteString(":reboot\n")
	b.WriteString("echo Rebooting...\n")
	b.WriteString("reboot\n\n")

	b.WriteString(":poweroff\n")
	b.WriteString("echo Shutting down...\n")
	b.WriteString("poweroff || echo Poweroff is not supported by this firmware\n")
	b.WriteString("goto start\n\n")

	b.WriteString(":shell\n")
	b.WriteString("echo Type 'exit' to return to the boot menu.\n")
	b.WriteString("shell\n")
	b.WriteString("goto start\n\n")

	b.WriteString(":failed\n")
	b.WriteString("imgfree\n")
	b.WriteString("echo Boot failed! Returning to menu in 5 seconds...\n")
	b.WriteString("sleep 5\n")
	b.WriteString("goto start\n")

	return b.String()
}

// GenerateGRUBConfig generates a GRUB2 configuration for UEFI Secure Boot
// (shimx64.efi -> grubx64.efi -> grub.cfg) with a 5-second timeout, Linux Deploy Agent
// default entry, optional WinPE ISO entries, and a local disk fallback.
func GenerateGRUBConfig(serverIP string, httpPort int, winpeISOs []string) string {
	httpHost := fmt.Sprintf("(http,%s:%d)", serverIP, httpPort)
	serverURL := fmt.Sprintf("http://%s:%d", serverIP, httpPort)

	var b strings.Builder
	b.WriteString("if serial --unit=0 --speed=115200; then\n")
	b.WriteString("    terminal_input --append serial\n")
	b.WriteString("    terminal_output --append serial\n")
	b.WriteString("fi\n\n")
	b.WriteString("insmod all_video\n")
	b.WriteString("insmod efi_gop\n")
	b.WriteString("set gfxmode=auto\n")
	b.WriteString("set gfxpayload=keep\n\n")
	b.WriteString("set default=0\n")
	b.WriteString("set timeout=5\n")
	b.WriteString("set timeout_style=menu\n\n")

	b.WriteString("menuentry 'Linux Deploy Agent' {\n")
	b.WriteString("    echo 'Loading Linux Deploy Agent kernel...'\n")
	b.WriteString(fmt.Sprintf("    linux %s%slinux/vmlinuz server=%s quiet console=ttyS0 console=tty0\n", httpHost, contract.RouteBootAssetsPrefix, serverURL))
	b.WriteString("    echo 'Loading initial ramdisk...'\n")
	b.WriteString(fmt.Sprintf("    initrd %s%slinux/initramfs.cpio.zst\n", httpHost, contract.RouteBootAssetsPrefix))
	b.WriteString("}\n")

	b.WriteString("\nmenuentry 'Capture Windows Image' {\n")
	b.WriteString("    echo 'Loading Linux Capture Agent (Protected Capture Mode)...'\n")
	b.WriteString(fmt.Sprintf("    linux %s%slinux/vmlinuz server=%s lan_mode=capture quiet console=ttyS0 console=tty0\n", httpHost, contract.RouteBootAssetsPrefix, serverURL))
	b.WriteString("    echo 'Loading initial ramdisk...'\n")
	b.WriteString(fmt.Sprintf("    initrd %s%slinux/initramfs.cpio.zst\n", httpHost, contract.RouteBootAssetsPrefix))
	b.WriteString("}\n")

	for _, iso := range winpeISOs {
		cleanName := strings.TrimSpace(iso)
		if cleanName == "" {
			continue
		}
		safeLabel := strings.ReplaceAll(cleanName, "'", "")
		escaped := escapeURLPath(cleanName)
		b.WriteString(fmt.Sprintf("\nmenuentry 'WinPE ISO: %s' {\n", safeLabel))
		b.WriteString(fmt.Sprintf("    echo 'Loading iPXE UEFI (ipxe.efi) for WinPE ISO (%s)...'\n", safeLabel))
		b.WriteString(fmt.Sprintf("    chainloader %s%s%s/ipxe.efi\n", httpHost, contract.RouteBootWinPEUEFIPrefix, escaped))
		b.WriteString("}\n")
	}

	b.WriteString("\nmenuentry 'Boot Local Disk' {\n")
	b.WriteString("    exit\n")
	b.WriteString("}\n")

	b.WriteString("\nmenuentry 'Reboot' {\n")
	b.WriteString("    reboot\n")
	b.WriteString("}\n")

	b.WriteString("\nmenuentry 'Shutdown' {\n")
	b.WriteString("    halt\n")
	b.WriteString("}\n")

	return b.String()
}

func escapeURLPath(p string) string {
	parts := strings.Split(strings.ReplaceAll(p, "\\", "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// GenerateWinPEAutoBootIPXE generates a short iPXE script that immediately chains
// into the per-ISO wimboot script after UEFI GRUB2 chainloads snponly.efi.
func GenerateWinPEAutoBootIPXE(serverIP string, httpPort int, isoName string) string {
	baseURL := fmt.Sprintf("http://%s:%d", serverIP, httpPort)
	cleanName := strings.TrimSpace(isoName)
	escaped := escapeURLPath(cleanName)
	chainURL := fmt.Sprintf("%s%s%s/boot.ipxe?platform=${platform}", baseURL, contract.RouteBootWinPEISOPrefix, escaped)
	menuURL := fmt.Sprintf("%s/boot/boot.ipxe?menu=1", baseURL)

	var b strings.Builder
	b.WriteString("#!ipxe\n")
	b.WriteString(fmt.Sprintf("echo Auto-booting WinPE ISO (%s) via wimboot (${platform})...\n", cleanName))
	b.WriteString(fmt.Sprintf("chain %s || chain %s\n", chainURL, menuURL))
	return b.String()
}

// GenerateWinPEWimbootIPXE generates an iPXE script that boots a WinPE ISO via wimboot
// by streaming BCD, boot.sdi, and the resolved WIM file directly from inside the ISO.
// If the ISO does not contain WinPE boot files, it falls back to HTTP sanboot.
func GenerateWinPEWimbootIPXE(serverIP string, httpPort int, isoName, platform string, plan *WinPEISOPlan, fallbackBootMgrName, iscsiSANURI string) string {
	baseURL := fmt.Sprintf("http://%s:%d", serverIP, httpPort)
	cleanName := strings.TrimSpace(isoName)
	escapedISO := escapeURLPath(cleanName)
	menuURL := fmt.Sprintf("%s/boot/boot.ipxe?menu=1", baseURL)

	var b strings.Builder
	b.WriteString("#!ipxe\n")

	bcd, sdi, wim := plan.SelectForPlatform(platform)
	if bcd != nil && sdi != nil && wim != nil {
		fileURL := func(isoPath string) string {
			return fmt.Sprintf("%s%s%s/file?path=%s", baseURL, contract.RouteBootWinPEISOPrefix, escapedISO, url.QueryEscape(isoPath))
		}
		sdiName := wimbootInitrdName(sdi, "boot.sdi")
		wimName := wimbootInitrdName(wim, "boot.wim")
		platLabel := strings.TrimSpace(platform)
		if platLabel == "" {
			platLabel = "efi"
		}

		isBIOS := strings.EqualFold(platLabel, "pcbios") || strings.EqualFold(platLabel, "bios")
		bootMgr := plan.SelectBootMgrForPlatform(platform)

		b.WriteString(fmt.Sprintf("echo Loading WinPE from %s (%s)...\n", cleanName, platLabel))
		fallbackBM := strings.TrimSpace(fallbackBootMgrName)
		if bootMgr != nil {
			b.WriteString(fmt.Sprintf("echo   BootMgr  : %s\n", bootMgr.ISOPath))
		} else if fallbackBM != "" {
			b.WriteString(fmt.Sprintf("echo   BootMgr  : host fallback (%s)\n", fallbackBM))
		}
		b.WriteString(fmt.Sprintf("echo   BCD      : %s\n", bcd.ISOPath))
		b.WriteString(fmt.Sprintf("echo   boot.sdi : %s\n", sdi.ISOPath))
		b.WriteString(fmt.Sprintf("echo   WIM      : %s\n", wim.ISOPath))
		b.WriteString("imgfree\n")
		cleanSAN := strings.TrimSpace(iscsiSANURI)
		if cleanSAN != "" {
			b.WriteString(fmt.Sprintf("echo   iSCSI    : %s\n", cleanSAN))
			b.WriteString("set keep-san 1\n")
			b.WriteString(fmt.Sprintf("sanhook --drive 0x81 %s || echo Warning: iSCSI sanhook failed, continuing wimboot...\n", cleanSAN))
		}
		b.WriteString(fmt.Sprintf("kernel %s%spxe/wimboot || goto failed\n", baseURL, contract.RouteBootAssetsPrefix))
		if bootMgr != nil {
			bmName := "bootmgfw.efi"
			if isBIOS {
				if strings.HasSuffix(strings.ToLower(bootMgr.Name), ".exe") {
					bmName = "bootmgr.exe"
				} else {
					bmName = "bootmgr"
				}
			}
			b.WriteString(fmt.Sprintf("initrd --name %s %s %s || goto failed\n", bmName, fileURL(bootMgr.ISOPath), bmName))
		} else if fallbackBM != "" {
			hostBMURL := fmt.Sprintf("%s%s%s/host-bootmgr?platform=%s", baseURL, contract.RouteBootWinPEISOPrefix, escapedISO, url.QueryEscape(platLabel))
			b.WriteString(fmt.Sprintf("initrd --name %s %s %s || goto failed\n", fallbackBM, hostBMURL, fallbackBM))
		}
		if plan != nil && plan.IsWindowsSetup {
			b.WriteString(fmt.Sprintf("echo   Mode     : Windows Setup ISO (%s)\n", plan.InstallImage.ISOPath))
			b.WriteString(fmt.Sprintf("initrd --name winpeshl.ini %s%s%s/winpeshl.ini winpeshl.ini || goto failed\n", baseURL, contract.RouteBootWinPEISOPrefix, escapedISO))
			b.WriteString(fmt.Sprintf("initrd --name install.cmd %s%s%s/install.cmd install.cmd || goto failed\n", baseURL, contract.RouteBootWinPEISOPrefix, escapedISO))
		}
		bcdURL := fileURL(bcd.ISOPath)
		if !isBIOS {
			bcdURL += "&uefi_bcd=1"
		} else {
			bcdURL += "&wimboot_bcd=1"
		}
		b.WriteString(fmt.Sprintf("initrd --name BCD %s BCD || goto failed\n", bcdURL))
		b.WriteString(fmt.Sprintf("initrd --name %s %s %s || goto failed\n", sdiName, fileURL(sdi.ISOPath), sdiName))
		b.WriteString(fmt.Sprintf("initrd --name %s %s %s || goto failed\n", wimName, fileURL(wim.ISOPath), wimName))
		b.WriteString("boot || goto failed\n")
	} else {
		isoURL := fmt.Sprintf("%s%s%s", baseURL, contract.RouteWinPEPrefix, escapedISO)
		missing := make([]string, 0, 3)
		if bcd == nil {
			missing = append(missing, "BCD")
		}
		if sdi == nil {
			missing = append(missing, "boot.sdi")
		}
		if wim == nil {
			missing = append(missing, "WIM")
		}
		b.WriteString(fmt.Sprintf("echo No WinPE BCD/boot.sdi/WIM found in %s (missing: %s); trying HTTP sanboot...\n", cleanName, strings.Join(missing, ", ")))
		b.WriteString(fmt.Sprintf("sanboot --no-describe %s || goto failed\n", isoURL))
	}

	b.WriteString("\n:failed\n")
	if strings.TrimSpace(iscsiSANURI) != "" {
		b.WriteString("sanunhook --drive 0x81 ||\n")
	}
	b.WriteString("imgfree\n")
	b.WriteString("echo WinPE boot failed! Returning to menu in 8 seconds...\n")
	b.WriteString("sleep 8\n")
	b.WriteString(fmt.Sprintf("chain %s\n", menuURL))
	return b.String()
}

func sanitizeInitrdName(name, fallback string) string {
	n := strings.TrimSpace(name)
	if n == "" {
		return fallback
	}
	n = strings.ReplaceAll(n, " ", "_")
	return n
}

// GenerateWinPESetupWinpeshlINI returns a winpeshl.ini injected by wimboot into
// X:\Windows\System32 so Windows Setup ISOs run install.cmd before setup.exe.
func GenerateWinPESetupWinpeshlINI() string {
	return "[LaunchApps]\r\ninstall.cmd\r\n"
}

// GenerateWinPESetupInstallCMD generates a CRLF batch helper injected into Windows Setup
// WinPE ramdisks so users can auto-mount an SMB share (avoiding "missing media driver")
// or stream sources/install.wim|esd directly from the LAN Deploy HTTP server.
func GenerateWinPESetupInstallCMD(serverIP string, httpPort int, isoName, installImagePath, smbShareURL string) string {
	baseURL := fmt.Sprintf("http://%s:%d", serverIP, httpPort)
	escapedISO := escapeURLPath(strings.TrimSpace(isoName))
	if strings.TrimSpace(installImagePath) == "" {
		installImagePath = "sources/install.wim"
	}
	installURL := fmt.Sprintf("%s%s%s/file?path=%s", baseURL, contract.RouteBootWinPEISOPrefix, escapedISO, url.QueryEscape(installImagePath))
	winRelInstall := strings.ReplaceAll(installImagePath, "/", `\`)
	smbUNC := ""
	if s := strings.TrimSpace(smbShareURL); s != "" {
		smbUNC = strings.TrimRight(strings.ReplaceAll(s, "/", `\`), `\`)
	}

	var b strings.Builder
	wl := func(line string) {
		b.WriteString(line)
		b.WriteString("\r\n")
	}
	wl("@echo off")
	wl("title LAN Deploy - Windows Setup PXE Helper")
	wl("echo ================================================================")
	wl(fmt.Sprintf("echo  LAN Deploy Windows Setup ISO: %s", strings.TrimSpace(isoName)))
	wl(fmt.Sprintf("echo  Server HTTP : %s", baseURL))
	wl("echo ================================================================")
	wl("echo Initializing WinPE network (wpeinit)...")
	wl("wpeinit")
	wl(fmt.Sprintf("for /L %%%%i in (1,1,15) do (ping -n 1 -w 1000 %s >nul 2>&1 && goto :net_ok)", serverIP))
	wl(":net_ok")
	wl("")
	if smbUNC != "" {
		wl(fmt.Sprintf("echo Trying configured SMB share: %s ...", smbUNC))
		wl(fmt.Sprintf(`net use Z: "%s" >nul 2>&1`, smbUNC))
		wl(fmt.Sprintf(`if exist "Z:\%s" (`, winRelInstall))
		wl(fmt.Sprintf(`    echo Found Z:\%s - launching Windows Setup...`, winRelInstall))
		wl(fmt.Sprintf(`    X:\setup.exe /installfrom:"Z:\%s"`, winRelInstall))
		wl("    goto :eof")
		wl(")")
	}
	wl(fmt.Sprintf(`net use Z: "\\%s\winpe" >nul 2>&1`, serverIP))
	wl(fmt.Sprintf(`if exist "Z:\%s" (`, winRelInstall))
	wl(fmt.Sprintf(`    echo Found Z:\%s - launching Windows Setup...`, winRelInstall))
	wl(fmt.Sprintf(`    X:\setup.exe /installfrom:"Z:\%s"`, winRelInstall))
	wl("    goto :eof")
	wl(")")
	wl("")
	wl(":menu")
	wl("echo.")
	wl("echo Windows Setup needs access to install.wim/install.esd (not inside boot.wim).")
	wl(fmt.Sprintf("echo Direct HTTP URL : %s", installURL))
	wl("echo.")
	wl(`echo   [1] Connect SMB share (e.g. \\SERVER\winpe) and run setup.exe`)
	wl(`echo   [2] Launch X:\setup.exe directly (e.g. USB / local disk)`)
	wl("echo   [3] Open Command Prompt (cmd.exe)")
	wl("set /p CHOICE=Select [1-3]: ")
	wl(`if "%CHOICE%"=="1" goto :mount_smb`)
	wl(`if "%CHOICE%"=="2" goto :run_setup`)
	wl(`if "%CHOICE%"=="3" goto :shell`)
	wl("goto :menu")
	wl("")
	wl(":mount_smb")
	wl(fmt.Sprintf(`set /p SMB_PATH=SMB share path (default \\%s\winpe): `, serverIP))
	wl(fmt.Sprintf(`if "%%SMB_PATH%%"=="" set SMB_PATH=\\%s\winpe`, serverIP))
	wl("set /p SMB_USER=Username (leave blank for guest): ")
	wl("net use Z: /delete /y >nul 2>&1")
	wl(`if "%SMB_USER%"=="" (`)
	wl(`    net use Z: "%SMB_PATH%"`)
	wl(") else (")
	wl(`    net use Z: "%SMB_PATH%" /user:"%SMB_USER%" *`)
	wl(")")
	wl("if errorlevel 1 goto :menu")
	wl(fmt.Sprintf(`if exist "Z:\%s" (`, winRelInstall))
	wl(fmt.Sprintf(`    X:\setup.exe /installfrom:"Z:\%s"`, winRelInstall))
	wl("    goto :eof")
	wl(")")
	wl(`if exist "Z:\setup.exe" (`)
	wl(`    Z:\setup.exe`)
	wl("    goto :eof")
	wl(")")
	wl("echo Mounted Z:, but setup.exe / install image not found at root. Opening cmd...")
	wl("cmd.exe")
	wl("goto :menu")
	wl("")
	wl(":run_setup")
	wl(`X:\setup.exe`)
	wl("goto :menu")
	wl("")
	wl(":shell")
	wl("cmd.exe")
	wl("goto :menu")
	return b.String()
}
