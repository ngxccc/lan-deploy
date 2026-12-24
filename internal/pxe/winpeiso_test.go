package pxe

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
	"unicode/utf16"
)

// buildSyntheticJolietISO constructs a valid minimal ISO9660+Joliet image in memory
// containing the given map of "dir/file" -> content bytes.
func buildSyntheticJolietISO(t *testing.T, files map[string][]byte) []byte {
	t.Helper()

	type node struct {
		name     string
		isDir    bool
		data     []byte
		children map[string]*node
		lba      uint32
		size     uint32
		dirBytes []byte
	}
	root := &node{isDir: true, children: map[string]*node{}}
	for p, content := range files {
		parts := strings.Split(strings.Trim(p, "/"), "/")
		cur := root
		for i, part := range parts {
			isLast := i == len(parts)-1
			if cur.children == nil {
				cur.children = map[string]*node{}
			}
			child, ok := cur.children[part]
			if !ok {
				child = &node{name: part, isDir: !isLast}
				if !isLast {
					child.children = map[string]*node{}
				}
				cur.children[part] = child
			}
			if isLast {
				child.data = content
				child.size = uint32(len(content))
			}
			cur = child
		}
	}

	encodeUCS2BE := func(s string) []byte {
		u16 := utf16.Encode([]rune(s))
		out := make([]byte, len(u16)*2)
		for i, v := range u16 {
			binary.BigEndian.PutUint16(out[2*i:2*i+2], v)
		}
		return out
	}

	makeDirRec := func(nameBytes []byte, lba, size uint32, isDir bool) []byte {
		recLen := 33 + len(nameBytes)
		if recLen%2 == 1 {
			recLen++
		}
		rec := make([]byte, recLen)
		rec[0] = byte(recLen)
		binary.LittleEndian.PutUint32(rec[2:6], lba)
		binary.BigEndian.PutUint32(rec[6:10], lba)
		binary.LittleEndian.PutUint32(rec[10:14], size)
		binary.BigEndian.PutUint32(rec[14:18], size)
		if isDir {
			rec[25] = 0x02
		}
		binary.LittleEndian.PutUint16(rec[28:30], 1)
		binary.BigEndian.PutUint16(rec[30:32], 1)
		rec[32] = byte(len(nameBytes))
		copy(rec[33:], nameBytes)
		return rec
	}

	// Collect all nodes in deterministic order.
	var dirs []*node
	var leafFiles []*node
	var collect func(n *node)
	collect = func(n *node) {
		dirs = append(dirs, n)
		// deterministic sort
		names := make([]string, 0, len(n.children))
		for k := range n.children {
			names = append(names, k)
		}
		for i := 0; i < len(names); i++ {
			for j := i + 1; j < len(names); j++ {
				if names[j] < names[i] {
					names[i], names[j] = names[j], names[i]
				}
			}
		}
		for _, name := range names {
			ch := n.children[name]
			if ch.isDir {
				collect(ch)
			} else {
				leafFiles = append(leafFiles, ch)
			}
		}
	}
	collect(root)

	// Sectors: 0..15 system area, 16 PVD, 17 Joliet SVD, 18 Terminator, 19+ dirs & files.
	nextLBA := uint32(19)
	for _, d := range dirs {
		d.lba = nextLBA
		d.size = isoSectorSize
		nextLBA++
	}
	for _, f := range leafFiles {
		f.lba = nextLBA
		sectors := (uint32(len(f.data)) + isoSectorSize - 1) / isoSectorSize
		if sectors == 0 {
			sectors = 1
		}
		nextLBA += sectors
	}

	// Build Joliet directory sectors.
	for _, d := range dirs {
		var buf bytes.Buffer
		buf.Write(makeDirRec([]byte{0x00}, d.lba, d.size, true))
		buf.Write(makeDirRec([]byte{0x01}, root.lba, root.size, true))
		for name, ch := range d.children {
			recName := encodeUCS2BE(name)
			if !ch.isDir {
				recName = encodeUCS2BE(name + ";1")
			}
			buf.Write(makeDirRec(recName, ch.lba, ch.size, ch.isDir))
		}
		sec := make([]byte, isoSectorSize)
		copy(sec, buf.Bytes())
		d.dirBytes = sec
	}

	img := make([]byte, int(nextLBA)*isoSectorSize)

	writeVD := func(sector int, vdType byte, joliet bool) {
		vd := img[sector*isoSectorSize : (sector+1)*isoSectorSize]
		vd[0] = vdType
		copy(vd[1:6], "CD001")
		vd[6] = 1
		if joliet {
			copy(vd[88:91], []byte("%/E"))
		}
		binary.LittleEndian.PutUint16(vd[128:130], isoSectorSize)
		binary.BigEndian.PutUint16(vd[130:132], isoSectorSize)
		rootRec := makeDirRec([]byte{0x00}, root.lba, root.size, true)
		copy(vd[156:156+len(rootRec)], rootRec)
	}
	writeVD(16, 1, false)
	writeVD(17, 2, true)
	term := img[18*isoSectorSize : 19*isoSectorSize]
	term[0] = 0xFF
	copy(term[1:6], "CD001")
	term[6] = 1

	for _, d := range dirs {
		copy(img[int(d.lba)*isoSectorSize:], d.dirBytes)
	}
	for _, f := range leafFiles {
		copy(img[int(f.lba)*isoSectorSize:], f.data)
	}
	return img
}

func encodeUTF16LE(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[2*i:2*i+2], v)
	}
	return out
}

func TestInspectWinPEISO_StandardAndAnhdvLayouts(t *testing.T) {
	t.Run("AnhdvBoot_MultiWIM_BCDMatch", func(t *testing.T) {
		fakeBCD := append([]byte("regf\x00\x00\x00\x00"), encodeUTF16LE(`\WIM\W11x64.wim`)...)
		fakeBCD = append(fakeBCD, 0, 0)
		isoData := buildSyntheticJolietISO(t, map[string][]byte{
			"EFI/Microsoft/Boot/BCD": fakeBCD,
			"Boot/boot.sdi":          []byte("SDI-PAYLOAD"),
			"WIM/W11x64.wim":         []byte("WIM-WIN11-X64-DATA"),
			"WIM/W10x86.wim":         []byte("WIM-WIN10-X86-DATA"),
		})

		plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "anhdv-boot-free-27.1.0.iso")
		if err != nil {
			t.Fatalf("InspectWinPEISOReader failed: %v", err)
		}

		bcd, sdi, wim := plan.SelectForPlatform("efi")
		if bcd == nil || bcd.ISOPath != "efi/microsoft/boot/bcd" {
			t.Fatalf("unexpected UEFI BCD: %+v", bcd)
		}
		if sdi == nil || sdi.ISOPath != "boot/boot.sdi" {
			t.Fatalf("unexpected BootSDI: %+v", sdi)
		}
		if wim == nil || wim.ISOPath != "wim/w11x64.wim" || wim.Name != "W11x64.wim" {
			t.Fatalf("expected WIM W11x64.wim matched from BCD, got: %+v", wim)
		}

		gotWIM, err := io.ReadAll(OpenISOFileReader(bytes.NewReader(isoData), wim))
		if err != nil || string(gotWIM) != "WIM-WIN11-X64-DATA" {
			t.Fatalf("OpenISOFileReader got %q (err=%v), want WIM-WIN11-X64-DATA", string(gotWIM), err)
		}

		script := GenerateWinPEWimbootIPXE("192.168.50.1", 8080, "anhdv-boot-free-27.1.0.iso", "efi", plan, "", "")
		for _, want := range []string{
			"kernel http://192.168.50.1:8080/boot/assets/pxe/wimboot",
			"initrd --name BCD http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/file?path=efi%2Fmicrosoft%2Fboot%2Fbcd&uefi_bcd=1 BCD",
			"initrd --name boot.sdi http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/file?path=boot%2Fboot.sdi boot.sdi",
			"initrd --name wim_w11x64.wim http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/file?path=wim%2Fw11x64.wim wim_w11x64.wim",
			"boot || goto failed",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("wimboot script missing %q\nfull script:\n%s", want, script)
			}
		}
	})

	t.Run("StandardWinPE_SourcesBootWim", func(t *testing.T) {
		isoData := buildSyntheticJolietISO(t, map[string][]byte{
			"efi/microsoft/boot/bcd": []byte("UEFI-BCD"),
			"boot/bcd":               []byte("BIOS-BCD"),
			"boot/boot.sdi":          []byte("SDI"),
			"sources/boot.wim":       []byte("STANDARD-BOOT-WIM"),
		})

		plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "Win11PE.iso")
		if err != nil {
			t.Fatalf("InspectWinPEISOReader failed: %v", err)
		}
		ebcd, _, ewim := plan.SelectForPlatform("efi")
		lbcd, _, lwim := plan.SelectForPlatform("pcbios")
		if ebcd == nil || ebcd.ISOPath != "efi/microsoft/boot/bcd" {
			t.Fatalf("expected efi/microsoft/boot/bcd, got %+v", ebcd)
		}
		if lbcd == nil || lbcd.ISOPath != "boot/bcd" {
			t.Fatalf("expected boot/bcd, got %+v", lbcd)
		}
		if ewim == nil || ewim.ISOPath != "sources/boot.wim" || lwim == nil || lwim.ISOPath != "sources/boot.wim" {
			t.Fatalf("expected sources/boot.wim, got efi=%+v bios=%+v", ewim, lwim)
		}
	})
}

func TestOpenISOFileReader_MultiExtentSeek(t *testing.T) {
	backing := bytes.NewReader([]byte("AAAABBBBCCCC"))
	f := &WinPEISOFile{
		Name: "multi.wim",
		Size: 8,
		Extents: []ISOExtent{
			{Offset: 0, Size: 4},
			{Offset: 8, Size: 4},
		},
	}
	rs := OpenISOFileReader(backing, f)
	all, err := io.ReadAll(rs)
	if err != nil || string(all) != "AAAACCCC" {
		t.Fatalf("got %q (err=%v), want AAAACCCC", string(all), err)
	}
	if pos, err := rs.Seek(2, io.SeekStart); err != nil || pos != 2 {
		t.Fatalf("Seek failed: pos=%d err=%v", pos, err)
	}
	tail, err := io.ReadAll(rs)
	if err != nil || string(tail) != "AACCCC" {
		t.Fatalf("after seek got %q (err=%v), want AACCCC", string(tail), err)
	}
}

func TestInspectWinPEISO_ESDAndWindowsSetupISO(t *testing.T) {
	t.Run("WinPE_ESD_BootImage", func(t *testing.T) {
		fakeBCD := append([]byte("regf\x00\x00\x00\x00"), encodeUTF16LE(`\WIM\Win11PE.esd`)...)
		fakeBCD = append(fakeBCD, 0, 0)
		isoData := buildSyntheticJolietISO(t, map[string][]byte{
			"EFI/Microsoft/Boot/BCD": fakeBCD,
			"Boot/boot.sdi":          []byte("SDI"),
			"WIM/Win11PE.esd":        []byte("ESD-BOOT-IMAGE"),
		})
		plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "Win11PE_ESD.iso")
		if err != nil {
			t.Fatalf("InspectWinPEISOReader failed: %v", err)
		}
		if plan.IsWindowsSetup {
			t.Fatalf("expected IsWindowsSetup=false for pure WinPE ESD")
		}
		_, _, bootImg := plan.SelectForPlatform("efi")
		if bootImg == nil || bootImg.Name != "Win11PE.esd" {
			t.Fatalf("expected Win11PE.esd, got %+v", bootImg)
		}
	})

	t.Run("WindowsSetupISO_InjectsWinpeshlAndInstallCMD", func(t *testing.T) {
		isoData := buildSyntheticJolietISO(t, map[string][]byte{
			"efi/microsoft/boot/bcd": []byte("UEFI-BCD"),
			"boot/boot.sdi":          []byte("SDI"),
			"sources/boot.wim":       []byte("SETUP-BOOT-WIM"),
			"sources/install.esd":    []byte("INSTALL-ESD-IMAGE"),
		})
		plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "Win11_24H2.iso")
		if err != nil {
			t.Fatalf("InspectWinPEISOReader failed: %v", err)
		}
		if !plan.IsWindowsSetup || plan.InstallImage == nil || plan.InstallImage.ISOPath != "sources/install.esd" {
			t.Fatalf("expected IsWindowsSetup=true with sources/install.esd, got %+v", plan)
		}
		script := GenerateWinPEWimbootIPXE("192.168.50.1", 8080, "Win11_24H2.iso", "efi", plan, "", "")
		for _, want := range []string{
			"initrd --name winpeshl.ini http://192.168.50.1:8080/boot/winpe-iso/Win11_24H2.iso/winpeshl.ini winpeshl.ini",
			"initrd --name install.cmd http://192.168.50.1:8080/boot/winpe-iso/Win11_24H2.iso/install.cmd install.cmd",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("Windows Setup wimboot script missing %q\nfull script:\n%s", want, script)
			}
		}
		cmd := GenerateWinPESetupInstallCMD("192.168.50.1", 8080, "Win11_24H2.iso", "sources/install.esd", "//192.168.50.1/images")
		if !strings.Contains(cmd, `X:\setup.exe /installfrom:"Z:\sources\install.esd"`) || !strings.Contains(cmd, "wpeinit") {
			t.Errorf("unexpected install.cmd content:\n%s", cmd)
		}
	})
}

func TestPatchBCDForWimboot_AndEFIBCDHiveScan(t *testing.T) {
	// 1. PatchBCDForWimboot rewrites winload.exe -> winload.efi (when uefi=true) and flattens
	// non-standard WIM/SDI folder paths in-place while leaving standard wimboot folders intact.
	biosHive := make([]byte, 4096)
	copy(biosHive[0:4], "regf")
	copy(biosHive[512:], encodeUTF16LE(`\Windows\System32\Boot\winload.exe`))
	copy(biosHive[700:], encodeUTF16LE(`\WIM\W11PE64.wim`))
	copy(biosHive[800:], encodeUTF16LE(`\SBoot\boot.sdi`))
	copy(biosHive[900:], encodeUTF16LE(`\Sources\boot.wim`))
	copy(biosHive[1000:], encodeUTF16LE(`\Boot\boot.sdi`))

	patchedUEFI, changed := PatchBCDForWimboot(biosHive, true)
	if !changed {
		t.Fatal("expected PatchBCDForWimboot(uefi=true) to report changed=true")
	}
	if len(patchedUEFI) != len(biosHive) {
		t.Fatalf("patched length %d != original %d", len(patchedUEFI), len(biosHive))
	}
	if !containsUTF16LEFold(patchedUEFI, "winload.efi") || containsUTF16LEFold(patchedUEFI, "winload.exe") {
		t.Fatal("expected winload.exe to be replaced with winload.efi")
	}
	if !containsUTF16LEFold(patchedUEFI, `\WIM_W11PE64.wim`) || containsUTF16LEFold(patchedUEFI, `\WIM\W11PE64.wim`) {
		t.Fatal(`expected \WIM\W11PE64.wim to be flattened to \WIM_W11PE64.wim`)
	}
	if !containsUTF16LEFold(patchedUEFI, `\SBoot_boot.sdi`) || containsUTF16LEFold(patchedUEFI, `\SBoot\boot.sdi`) {
		t.Fatal(`expected \SBoot\boot.sdi to be flattened to \SBoot_boot.sdi`)
	}
	if !containsUTF16LEFold(patchedUEFI, `\Sources\boot.wim`) || !containsUTF16LEFold(patchedUEFI, `\Boot\boot.sdi`) {
		t.Fatal(`expected standard wimboot paths \Sources\boot.wim and \Boot\boot.sdi to remain untouched`)
	}

	// BIOS mode keeps winload.exe intact while still flattening custom directories.
	patchedBIOS, changedBIOS := PatchBCDForWimboot(biosHive, false)
	if !changedBIOS {
		t.Fatal("expected PatchBCDForWimboot(uefi=false) to report changed=true")
	}
	if !containsUTF16LEFold(patchedBIOS, "winload.exe") || containsUTF16LEFold(patchedBIOS, "winload.efi") {
		t.Fatal("expected BIOS mode to keep winload.exe untouched")
	}
	if !containsUTF16LEFold(patchedBIOS, `\WIM_W11PE64.wim`) {
		t.Fatal(`expected BIOS mode to flatten \WIM\W11PE64.wim to \WIM_W11PE64.wim`)
	}

	// 2. findEFIBCDHive discovers non-standard UEFI BCD hive (e.g. efi/microsoft/boot/b64)
	uefiHive := make([]byte, 4096)
	copy(uefiHive[0:4], "regf")
	copy(uefiHive[512:], encodeUTF16LE(`\Windows\System32\winload.efi`))
	copy(uefiHive[600:], encodeUTF16LE(`\WIM\W11PE64.wim`))

	isoData := buildSyntheticJolietISO(t, map[string][]byte{
		"EFI/Microsoft/Boot/b64": uefiHive,
		"Boot/BCD":               biosHive,
		"Boot/boot.sdi":          []byte("SDI"),
		"WIM/W11PE64.wim":        []byte("WIM-DATA"),
	})
	plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "anhdv.iso")
	if err != nil {
		t.Fatalf("InspectWinPEISOReader failed: %v", err)
	}
	if plan.UEFIBCD == nil || plan.UEFIBCD.ISOPath != "efi/microsoft/boot/b64" {
		t.Fatalf("expected efi/microsoft/boot/b64 for UEFI BCD, got %+v", plan.UEFIBCD)
	}
	if plan.LegacyBCD == nil || plan.LegacyBCD.ISOPath != "boot/bcd" {
		t.Fatalf("expected boot/bcd for Legacy BCD, got %+v", plan.LegacyBCD)
	}
}

func TestInspectWinPEISODetectsBootMgrAndEmitsInitrd(t *testing.T) {
	grubFake := make([]byte, 80*1024)
	copy(grubFake[0:2], "MZ")
	copy(grubFake[128:], "GNU GRUB version 2.14")

	winBootMgr := make([]byte, 80*1024)
	copy(winBootMgr[0:2], "MZ")
	copy(winBootMgr[256:], "bootmgfw.pdb")

	isoData := buildSyntheticJolietISO(t, map[string][]byte{
		"EFI/Boot/bootx64.efi":   grubFake,
		"EFI/Boot/winmgr.efi":    winBootMgr,
		"EFI/Microsoft/Boot/BCD": []byte("BCD"),
		"Boot/boot.sdi":          []byte("SDI"),
		"Boot/bootmgr":           []byte("BOOTMGR"),
		"WIM/W11PE64.wim":        []byte("WIM-DATA"),
	})

	plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "anhdv-boot.iso")
	if err != nil {
		t.Fatalf("InspectWinPEISOReader failed: %v", err)
	}
	if plan.UEFIBootMgr == nil || plan.UEFIBootMgr.ISOPath != "efi/boot/winmgr.efi" {
		t.Fatalf("expected efi/boot/winmgr.efi (skipping GRUB bootx64.efi), got %+v", plan.UEFIBootMgr)
	}
	if plan.LegacyBootMgr == nil || plan.LegacyBootMgr.ISOPath != "boot/bootmgr" {
		t.Fatalf("expected boot/bootmgr, got %+v", plan.LegacyBootMgr)
	}

	uefiScript := GenerateWinPEWimbootIPXE("192.168.50.1", 8080, "anhdv-boot.iso", "efi", plan, "", "")
	if !strings.Contains(uefiScript, "initrd --name bootmgfw.efi http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot.iso/file?path=efi%2Fboot%2Fwinmgr.efi bootmgfw.efi || goto failed") {
		t.Fatalf("expected bootmgfw.efi initrd in UEFI script, got:\n%s", uefiScript)
	}

	biosScript := GenerateWinPEWimbootIPXE("192.168.50.1", 8080, "anhdv-boot.iso", "pcbios", plan, "", "")
	if !strings.Contains(biosScript, "initrd --name bootmgr http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot.iso/file?path=boot%2Fbootmgr bootmgr || goto failed") {
		t.Fatalf("expected bootmgr initrd in BIOS script, got:\n%s", biosScript)
	}
}

func TestInspectWinPEISO_NHVBootRenamedSDIByMagic(t *testing.T) {
	bcdHive := make([]byte, 4096)
	copy(bcdHive[0:4], "regf")
	copy(bcdHive[512:], encodeUTF16LE(`\Boot\nhvboot`))
	copy(bcdHive[600:], encodeUTF16LE(`\NHV\NHV-WPE.wim`))

	sdiPayload := make([]byte, 8192)
	copy(sdiPayload[0:8], "$SDI0001")

	isoData := buildSyntheticJolietISO(t, map[string][]byte{
		"Boot/BCD":               bcdHive,
		"EFI/Microsoft/Boot/BCD": bcdHive,
		"Boot/nhvboot":           sdiPayload,
		"NHV/NHV-WPE.wim":        []byte("NHV-WINPE-DATA"),
		"NHV/NHV-APPS.wim":       []byte("NHV-APPS-DATA"),
	})

	plan, err := InspectWinPEISOReader(bytes.NewReader(isoData), int64(len(isoData)), "NHV-BOOT-2026-V2600-EXTREME.iso")
	if err != nil {
		t.Fatalf("InspectWinPEISOReader failed: %v", err)
	}
	if plan.BootSDI == nil || plan.BootSDI.ISOPath != "boot/nhvboot" {
		t.Fatalf("expected BootSDI boot/nhvboot via $SDI0001 magic, got %+v", plan.BootSDI)
	}

	for _, plat := range []string{"pcbios", "efi"} {
		script := GenerateWinPEWimbootIPXE("192.168.1.200", 8080, "NHV-BOOT-2026-V2600-EXTREME.iso", plat, plan, "bootmgr.exe", "")
		for _, want := range []string{
			"kernel http://192.168.1.200:8080/boot/assets/pxe/wimboot",
			"initrd --name nhvboot http://192.168.1.200:8080/boot/winpe-iso/NHV-BOOT-2026-V2600-EXTREME.iso/file?path=boot%2Fnhvboot nhvboot || goto failed",
			"initrd --name nhv_nhv-wpe.wim http://192.168.1.200:8080/boot/winpe-iso/NHV-BOOT-2026-V2600-EXTREME.iso/file?path=nhv%2Fnhv-wpe.wim nhv_nhv-wpe.wim || goto failed",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("[%s] script missing %q\nfull script:\n%s", plat, want, script)
			}
		}
		if strings.Contains(script, "sanboot") {
			t.Errorf("[%s] unexpected sanboot fallback:\n%s", plat, script)
		}
	}
}

func TestGenerateWinPEWimbootIPXE_HostFallbackBootMgrAndRenamedLegacy(t *testing.T) {
	bcdHive := make([]byte, 4096)
	copy(bcdHive[0:4], "regf")
	copy(bcdHive[512:], encodeUTF16LE(`\Boot\nhvboot`))
	copy(bcdHive[600:], encodeUTF16LE(`\NHV\NHV-WPE.wim`))

	sdiPayload := make([]byte, 8192)
	copy(sdiPayload[0:8], "$SDI0001")

	strippedISO := buildSyntheticJolietISO(t, map[string][]byte{
		"Boot/BCD":        bcdHive,
		"Boot/nhvboot":    sdiPayload,
		"NHV/NHV-WPE.wim": []byte("WIM"),
	})
	plan1, err := InspectWinPEISOReader(bytes.NewReader(strippedISO), int64(len(strippedISO)), "nhv.iso")
	if err != nil {
		t.Fatalf("InspectWinPEISOReader failed: %v", err)
	}
	if plan1.LegacyBootMgr != nil {
		t.Fatalf("expected nil LegacyBootMgr on stripped ISO, got %+v", plan1.LegacyBootMgr)
	}
	script1 := GenerateWinPEWimbootIPXE("192.168.1.200", 8080, "nhv.iso", "pcbios", plan1, "bootmgr.exe", "")
	wantFallback := "initrd --name bootmgr.exe http://192.168.1.200:8080/boot/winpe-iso/nhv.iso/host-bootmgr?platform=pcbios bootmgr.exe || goto failed"
	if !strings.Contains(script1, wantFallback) {
		t.Fatalf("expected host fallback bootmgr.exe initrd %q, got:\n%s", wantFallback, script1)
	}

	renamedBM := make([]byte, 80*1024)
	copy(renamedBM[128:], "BMXH")
	copy(renamedBM[512:], "BOOTMGR")
	isoWithBM := buildSyntheticJolietISO(t, map[string][]byte{
		"Boot/BCD":        bcdHive,
		"Boot/nhvboot":    sdiPayload,
		"Boot/nhvmgr":     renamedBM,
		"NHV/NHV-WPE.wim": []byte("WIM"),
	})
	plan2, err := InspectWinPEISOReader(bytes.NewReader(isoWithBM), int64(len(isoWithBM)), "nhv2.iso")
	if err != nil {
		t.Fatalf("InspectWinPEISOReader failed: %v", err)
	}
	if plan2.LegacyBootMgr == nil || plan2.LegacyBootMgr.ISOPath != "boot/nhvmgr" {
		t.Fatalf("expected boot/nhvmgr detected as LegacyBootMgr, got %+v", plan2.LegacyBootMgr)
	}
}

func TestContainsASCIIFoldZeroAlloc(t *testing.T) {
	haystack := append(bytes.Repeat([]byte("x"), 4096), []byte("...BoOtMgFw.PdB...")...)
	if !containsASCIIFold(haystack, "bootmgfw.pdb") {
		t.Fatal("expected containsASCIIFold to match mixed-case signature")
	}
	if containsASCIIFold(haystack, "notpresent") {
		t.Fatal("unexpected match for absent needle")
	}
	allocs := testing.AllocsPerRun(50, func() {
		_ = containsASCIIFold(haystack, "bootmgfw.pdb")
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs/op for containsASCIIFold, got %.1f", allocs)
	}
}

func TestGenerateWinPEWimbootIPXE_WithISCSISanhook(t *testing.T) {
	plan := &WinPEISOPlan{
		ISOName: "anhdv-boot-free-27.1.0.iso",
		UEFIBCD: &WinPEISOFile{ISOPath: "efi/microsoft/boot/bcd", Name: "bcd"},
		BootSDI: &WinPEISOFile{ISOPath: "boot/boot.sdi", Name: "boot.sdi"},
		UEFIWIM: &WinPEISOFile{ISOPath: "wim/w11x64.wim", Name: "w11x64.wim"},
	}
	sanURI := "iscsi:192.168.50.1::3260:0:iqn.2026-01.lan-deploy:anhdv-boot-free-27.1.0.iso"
	script := GenerateWinPEWimbootIPXE("192.168.50.1", 8080, "anhdv-boot-free-27.1.0.iso", "efi", plan, "", sanURI)
	for _, want := range []string{
		"set keep-san 1",
		"sanhook --drive 0x81 " + sanURI + " || echo Warning: iSCSI sanhook failed, continuing wimboot...",
		"sanunhook --drive 0x81 ||",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("expected script to contain %q\nfull script:\n%s", want, script)
		}
	}
}
