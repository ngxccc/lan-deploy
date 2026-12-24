package deploy

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"

	"lan-deploy/internal/contract"
)

const (
	regfHbinsBaseOffset = 0x1000
	regfInvalidOffset   = 0xFFFFFFFF
	regfMaxWalkDepth    = 8

	regTypeSZ     uint32 = 1
	regTypeBinary uint32 = 3
	regTypeDWORD  uint32 = 4

	bcdBootMgrObjectGUID = "{9dea862c-5cdd-4e70-acc1-f32b344d4795}"
	bcdElemAppDevice     = "11000001"
	bcdElemAppPath       = "12000002"
	bcdElemOSDevice      = "21000001"

	bcdPartitionElemSize    = 88
	bcdPartitionPayloadSize = 0x48
	bcdDeviceTypePartition  = 6
	bcdPartitionStyleGPT    = 0
	bcdPartitionStyleMBR    = 1
)

type regfValue struct {
	Type uint32
	Data []byte
}

type regfSubkey struct {
	Name   string
	Offset uint32
}

func readREGFCell(hive []byte, relOff uint32) ([]byte, error) {
	if relOff == regfInvalidOffset {
		return nil, fmt.Errorf("invalid REGF cell offset 0x%08X", relOff)
	}
	pos := uint64(regfHbinsBaseOffset) + uint64(relOff)
	if pos+4 > uint64(len(hive)) {
		return nil, fmt.Errorf("REGF cell offset 0x%X out of bounds (hive size %d)", relOff, len(hive))
	}
	rawSize := int32(binary.LittleEndian.Uint32(hive[pos : pos+4]))
	if rawSize >= 0 {
		return nil, fmt.Errorf("REGF cell at 0x%X is unallocated (size %d)", relOff, rawSize)
	}
	cellSize := uint64(-int64(rawSize))
	if cellSize < 8 || pos+cellSize > uint64(len(hive)) {
		return nil, fmt.Errorf("REGF cell at 0x%X has invalid size %d (hive size %d)", relOff, cellSize, len(hive))
	}
	return hive[pos+4 : pos+cellSize], nil
}

func decodeREGFName(raw []byte, compressedASCII bool) string {
	if compressedASCII {
		return string(raw)
	}
	return decodeUTF16LE(raw)
}

func decodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
	}
	return strings.TrimRight(string(utf16.Decode(u16)), "\x00")
}

func readREGFKeyName(nk []byte) (string, error) {
	if len(nk) < 76 || string(nk[0:2]) != "nk" {
		return "", fmt.Errorf("invalid nk cell")
	}
	flags := binary.LittleEndian.Uint16(nk[2:4])
	nameLen := int(binary.LittleEndian.Uint16(nk[72:74]))
	if 76+nameLen > len(nk) {
		return "", fmt.Errorf("nk key name length %d exceeds cell size %d", nameLen, len(nk))
	}
	return decodeREGFName(nk[76:76+nameLen], flags&0x0020 != 0), nil
}

func readREGFSubkeyOffsets(hive []byte, listOff uint32, depth int) ([]uint32, error) {
	if depth > regfMaxWalkDepth {
		return nil, fmt.Errorf("REGF subkey index nesting exceeds limit")
	}
	cell, err := readREGFCell(hive, listOff)
	if err != nil {
		return nil, err
	}
	if len(cell) < 4 {
		return nil, fmt.Errorf("truncated REGF subkey list at 0x%X", listOff)
	}
	sig := string(cell[0:2])
	count := int(binary.LittleEndian.Uint16(cell[2:4]))

	switch sig {
	case "lf", "lh":
		if 4+count*8 > len(cell) {
			return nil, fmt.Errorf("truncated %s list (%d entries) at 0x%X", sig, count, listOff)
		}
		out := make([]uint32, 0, count)
		for i := 0; i < count; i++ {
			out = append(out, binary.LittleEndian.Uint32(cell[4+i*8:8+i*8]))
		}
		return out, nil
	case "li":
		if 4+count*4 > len(cell) {
			return nil, fmt.Errorf("truncated li list (%d entries) at 0x%X", count, listOff)
		}
		out := make([]uint32, 0, count)
		for i := 0; i < count; i++ {
			out = append(out, binary.LittleEndian.Uint32(cell[4+i*4:8+i*4]))
		}
		return out, nil
	case "ri":
		if 4+count*4 > len(cell) {
			return nil, fmt.Errorf("truncated ri list (%d entries) at 0x%X", count, listOff)
		}
		var out []uint32
		for i := 0; i < count; i++ {
			subOff := binary.LittleEndian.Uint32(cell[4+i*4 : 8+i*4])
			sub, err := readREGFSubkeyOffsets(hive, subOff, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported REGF subkey list signature %q at 0x%X", sig, listOff)
	}
}

func listREGFSubkeys(hive []byte, parentOff uint32) ([]regfSubkey, error) {
	nk, err := readREGFCell(hive, parentOff)
	if err != nil {
		return nil, err
	}
	if len(nk) < 76 || string(nk[0:2]) != "nk" {
		return nil, fmt.Errorf("offset 0x%X is not an nk cell", parentOff)
	}
	numSub := binary.LittleEndian.Uint32(nk[20:24])
	subList := binary.LittleEndian.Uint32(nk[28:32])
	if numSub == 0 || subList == regfInvalidOffset {
		return nil, nil
	}
	offsets, err := readREGFSubkeyOffsets(hive, subList, 0)
	if err != nil {
		return nil, err
	}
	out := make([]regfSubkey, 0, len(offsets))
	for _, off := range offsets {
		child, err := readREGFCell(hive, off)
		if err != nil {
			return nil, err
		}
		name, err := readREGFKeyName(child)
		if err != nil {
			return nil, err
		}
		out = append(out, regfSubkey{Name: name, Offset: off})
	}
	return out, nil
}

func findREGFSubkey(hive []byte, parentOff uint32, target string) (uint32, bool, error) {
	subkeys, err := listREGFSubkeys(hive, parentOff)
	if err != nil {
		return 0, false, err
	}
	for _, sk := range subkeys {
		if strings.EqualFold(sk.Name, target) {
			return sk.Offset, true, nil
		}
	}
	return 0, false, nil
}

func readREGFKeyValues(hive []byte, nkOff uint32) (map[string]regfValue, error) {
	nk, err := readREGFCell(hive, nkOff)
	if err != nil {
		return nil, err
	}
	if len(nk) < 76 || string(nk[0:2]) != "nk" {
		return nil, fmt.Errorf("offset 0x%X is not an nk cell", nkOff)
	}
	numVals := int(binary.LittleEndian.Uint32(nk[36:40]))
	valListOff := binary.LittleEndian.Uint32(nk[40:44])
	vals := make(map[string]regfValue, numVals)
	if numVals == 0 || valListOff == regfInvalidOffset {
		return vals, nil
	}
	valList, err := readREGFCell(hive, valListOff)
	if err != nil {
		return nil, err
	}
	if numVals*4 > len(valList) {
		return nil, fmt.Errorf("value list at 0x%X too small for %d entries", valListOff, numVals)
	}
	for i := 0; i < numVals; i++ {
		vkOff := binary.LittleEndian.Uint32(valList[i*4 : i*4+4])
		vk, err := readREGFCell(hive, vkOff)
		if err != nil {
			return nil, err
		}
		if len(vk) < 20 || string(vk[0:2]) != "vk" {
			return nil, fmt.Errorf("offset 0x%X is not a vk cell", vkOff)
		}
		nameLen := int(binary.LittleEndian.Uint16(vk[2:4]))
		dataLenRaw := binary.LittleEndian.Uint32(vk[4:8])
		dataOff := binary.LittleEndian.Uint32(vk[8:12])
		vType := binary.LittleEndian.Uint32(vk[12:16])
		vFlags := binary.LittleEndian.Uint16(vk[16:18])
		if 20+nameLen > len(vk) {
			return nil, fmt.Errorf("vk value name length %d exceeds cell size %d", nameLen, len(vk))
		}
		name := decodeREGFName(vk[20:20+nameLen], vFlags&0x0001 != 0)

		var data []byte
		if dataLenRaw&0x80000000 != 0 {
			inlineLen := dataLenRaw & 0x7FFFFFFF
			if inlineLen > 4 {
				return nil, fmt.Errorf("invalid inline vk length %d for %q", inlineLen, name)
			}
			var tmp [4]byte
			binary.LittleEndian.PutUint32(tmp[:], dataOff)
			data = append([]byte(nil), tmp[:inlineLen]...)
		} else if dataLenRaw > 0 && dataOff != regfInvalidOffset {
			cellData, err := readREGFCell(hive, dataOff)
			if err != nil {
				return nil, err
			}
			if uint64(dataLenRaw) > uint64(len(cellData)) {
				return nil, fmt.Errorf("vk data length %d exceeds cell size %d for %q", dataLenRaw, len(cellData), name)
			}
			data = append([]byte(nil), cellData[:dataLenRaw]...)
		}
		vals[strings.ToLower(name)] = regfValue{Type: vType, Data: data}
	}
	return vals, nil
}

func resolveREGFPath(hive []byte, pathParts ...string) (uint32, bool, error) {
	if len(hive) < regfHbinsBaseOffset {
		return 0, false, fmt.Errorf("REGF hive too short (%d < %d)", len(hive), regfHbinsBaseOffset)
	}
	cur := binary.LittleEndian.Uint32(hive[0x24:0x28])
	for _, part := range pathParts {
		next, ok, err := findREGFSubkey(hive, cur, part)
		if err != nil {
			return 0, false, err
		}
		if !ok {
			return 0, false, nil
		}
		cur = next
	}
	return cur, true, nil
}

// VerifyBCDSystemStoreDescription validates that a BCD REGF hive carries the exact
// Description metadata required by Windows BcdOpenSystemStore / Sysprep_Specialize_Bcd (spbcd.dll):
//   - Description\System        (REG_DWORD) == 1
//   - Description\TreatAsSystem (REG_DWORD) == 1
//   - Description\KeyName       (REG_SZ)    == "BCD00000000"
//   - Description\FirmwareModified absent or 0
func VerifyBCDSystemStoreDescription(hive []byte) error {
	if err := VerifyREGFChecksum(hive); err != nil {
		return fmt.Errorf("verify BCD system store: %w", err)
	}
	descOff, found, err := resolveREGFPath(hive, "Description")
	if err != nil {
		return fmt.Errorf("verify BCD system store: walk Description: %w", err)
	}
	if !found {
		return fmt.Errorf("verify BCD system store: missing Description key")
	}
	vals, err := readREGFKeyValues(hive, descOff)
	if err != nil {
		return fmt.Errorf("verify BCD system store: read Description values: %w", err)
	}

	checkDWORD1 := func(name string) error {
		v, ok := vals[strings.ToLower(name)]
		if !ok {
			return fmt.Errorf("verify BCD system store: missing Description\\%s (REG_DWORD=1 required by BcdOpenSystemStore)", name)
		}
		if v.Type != regTypeDWORD || len(v.Data) != 4 {
			return fmt.Errorf("verify BCD system store: Description\\%s has type=%d len=%d (want REG_DWORD len=4)", name, v.Type, len(v.Data))
		}
		if got := binary.LittleEndian.Uint32(v.Data); got != 1 {
			return fmt.Errorf("verify BCD system store: Description\\%s=%d (want 1)", name, got)
		}
		return nil
	}

	if err := checkDWORD1("System"); err != nil {
		return err
	}
	if err := checkDWORD1("TreatAsSystem"); err != nil {
		return err
	}

	keyName, ok := vals["keyname"]
	if !ok {
		return fmt.Errorf("verify BCD system store: missing Description\\KeyName")
	}
	if keyName.Type != regTypeSZ {
		return fmt.Errorf("verify BCD system store: Description\\KeyName has type=%d (want REG_SZ)", keyName.Type)
	}
	if got := decodeUTF16LE(keyName.Data); !strings.EqualFold(got, "BCD00000000") {
		return fmt.Errorf("verify BCD system store: Description\\KeyName=%q (want %q)", got, "BCD00000000")
	}

	if fwMod, exists := vals["firmwaremodified"]; exists && fwMod.Type == regTypeDWORD && len(fwMod.Data) == 4 {
		if got := binary.LittleEndian.Uint32(fwMod.Data); got != 0 {
			return fmt.Errorf("verify BCD system store: unexpected Description\\FirmwareModified=%d (must be cleared)", got)
		}
	}
	return nil
}

// ReadBCDBootMgrPath returns the {bootmgr} application path element (12000002), if present.
func ReadBCDBootMgrPath(hive []byte) (string, bool, error) {
	if err := VerifyREGFChecksum(hive); err != nil {
		return "", false, err
	}
	elemOff, found, err := resolveREGFPath(hive, "Objects", bcdBootMgrObjectGUID, "Elements", bcdElemAppPath)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, nil
	}
	vals, err := readREGFKeyValues(hive, elemOff)
	if err != nil {
		return "", false, err
	}
	el, ok := vals["element"]
	if !ok || el.Type != regTypeSZ {
		return "", false, nil
	}
	return decodeUTF16LE(el.Data), true, nil
}

func isAllZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// ValidateBCDPartitionDescriptor verifies an 88-byte Windows BCD device/osdevice Element value
// (16-byte parent header + 72-byte physical BcdDevicePartitionData) for the target firmware mode.
//
// Exact Microsoft binary layout of the 88-byte Element:
//   - [0x00..0x0F] parent GUID (zeros for physical partition)
//   - [0x10..0x13] DeviceType = 6 (Partition)
//   - [0x14..0x17] Flags = 0
//   - [0x18..0x1B] DataSize = 0x48 (72)
//   - [0x1C..0x1F] Reserved = 0
//   - [0x20..0x2F] Partition GUID (GPT) or 8-byte LE byte offset + 8 zero bytes (MBR)
//   - [0x30..0x33] Reserved = 0
//   - [0x34..0x37] PartitionStyle: 0 = GPT, 1 = MBR
//   - [0x38..0x47] Disk GUID (GPT) or 4-byte LE MBR disk signature + 12 zero bytes (MBR)
//   - [0x48..0x57] 16 zero bytes
func ValidateBCDPartitionDescriptor(elem []byte, fw contract.FirmwareMode) error {
	if len(elem) != bcdPartitionElemSize {
		return fmt.Errorf("descriptor length=%d, want %d (physical BcdDevicePartitionData)", len(elem), bcdPartitionElemSize)
	}
	if !isAllZero(elem[0x00:0x10]) {
		return fmt.Errorf("non-zero 16-byte parent header at +0x00")
	}
	if devType := binary.LittleEndian.Uint32(elem[0x10:0x14]); devType != bcdDeviceTypePartition {
		return fmt.Errorf("DeviceType=%d at +0x10, want %d (Partition)", devType, bcdDeviceTypePartition)
	}
	if flags := binary.LittleEndian.Uint32(elem[0x14:0x18]); flags != 0 {
		return fmt.Errorf("Flags=0x%X at +0x14, want 0", flags)
	}
	if size := binary.LittleEndian.Uint32(elem[0x18:0x1C]); size != bcdPartitionPayloadSize {
		return fmt.Errorf("DataSize=0x%X at +0x18, want 0x%X", size, bcdPartitionPayloadSize)
	}
	if res := binary.LittleEndian.Uint32(elem[0x1C:0x20]); res != 0 {
		return fmt.Errorf("Reserved=0x%X at +0x1C, want 0", res)
	}
	if res30 := binary.LittleEndian.Uint32(elem[0x30:0x34]); res30 != 0 {
		return fmt.Errorf("unexpected non-zero field 0x%X at +0x30 (PartitionStyle belongs at +0x34)", res30)
	}
	if !isAllZero(elem[0x48:0x58]) {
		return fmt.Errorf("non-zero trailing padding at +0x48..+0x57")
	}

	style := binary.LittleEndian.Uint32(elem[0x34:0x38])
	switch fw {
	case contract.FirmwareUEFI:
		if style != bcdPartitionStyleGPT {
			return fmt.Errorf("PartitionStyle=%d at +0x34, want %d (GPT)", style, bcdPartitionStyleGPT)
		}
		if isAllZero(elem[0x20:0x30]) {
			return fmt.Errorf("GPT PartitionGUID at +0x20 is all zero")
		}
		if isAllZero(elem[0x38:0x48]) {
			return fmt.Errorf("GPT DiskGUID at +0x38 is all zero")
		}
	case contract.FirmwareLegacy:
		if style != bcdPartitionStyleMBR {
			return fmt.Errorf("PartitionStyle=%d at +0x34, want %d (MBR)", style, bcdPartitionStyleMBR)
		}
		if off := binary.LittleEndian.Uint64(elem[0x20:0x28]); off == 0 {
			return fmt.Errorf("MBR partition byte offset at +0x20 is 0")
		}
		if !isAllZero(elem[0x28:0x30]) {
			return fmt.Errorf("MBR upper partition bytes at +0x28..+0x2F must be zero")
		}
		if sig := binary.LittleEndian.Uint32(elem[0x38:0x3C]); sig == 0 {
			return fmt.Errorf("MBR disk signature at +0x38 is 0")
		}
		if !isAllZero(elem[0x3C:0x48]) {
			return fmt.Errorf("MBR trailing disk bytes at +0x3C..+0x47 must be zero")
		}
	default:
		return fmt.Errorf("unsupported firmware mode %q", fw)
	}
	return nil
}

// VerifyBCDDeviceDescriptors walks Objects/*/Elements/{11000001,21000001} in a BCD REGF hive
// and validates that every device/osdevice descriptor matches the exact physical GPT or MBR layout.
func VerifyBCDDeviceDescriptors(hive []byte, fw contract.FirmwareMode) error {
	if err := VerifyREGFChecksum(hive); err != nil {
		return fmt.Errorf("verify BCD device descriptors: %w", err)
	}
	objsOff, found, err := resolveREGFPath(hive, "Objects")
	if err != nil {
		return fmt.Errorf("verify BCD device descriptors: walk Objects: %w", err)
	}
	if !found {
		return fmt.Errorf("verify BCD device descriptors: missing Objects key")
	}
	objs, err := listREGFSubkeys(hive, objsOff)
	if err != nil {
		return fmt.Errorf("verify BCD device descriptors: list Objects: %w", err)
	}

	checked := 0
	for _, obj := range objs {
		elemsOff, hasElems, err := findREGFSubkey(hive, obj.Offset, "Elements")
		if err != nil {
			return fmt.Errorf("verify BCD device descriptors: walk %s\\Elements: %w", obj.Name, err)
		}
		if !hasElems {
			continue
		}
		for _, elemID := range []string{bcdElemAppDevice, bcdElemOSDevice} {
			elOff, ok, err := findREGFSubkey(hive, elemsOff, elemID)
			if err != nil {
				return fmt.Errorf("verify BCD device descriptors: walk %s\\Elements\\%s: %w", obj.Name, elemID, err)
			}
			if !ok {
				continue
			}
			vals, err := readREGFKeyValues(hive, elOff)
			if err != nil {
				return fmt.Errorf("verify BCD device descriptors: read %s\\Elements\\%s: %w", obj.Name, elemID, err)
			}
			v, ok := vals["element"]
			if !ok || v.Type != regTypeBinary {
				return fmt.Errorf("verify BCD device descriptors: %s\\Elements\\%s missing REG_BINARY Element", obj.Name, elemID)
			}
			if err := ValidateBCDPartitionDescriptor(v.Data, fw); err != nil {
				return fmt.Errorf("verify BCD device descriptors: %s\\Elements\\%s: %w", obj.Name, elemID, err)
			}
			checked++
		}
	}
	if checked < 3 {
		return fmt.Errorf("verify BCD device descriptors: found %d partition descriptors (want >=3 for bootmgr + osloader)", checked)
	}
	return nil
}

// BuildPhysicalGPTDescriptor builds the 72-byte (0x48) physical GPT BcdDevicePartitionData payload
// that follows the 16-byte zero parent header inside an 88-byte BCD device/osdevice Element.
func BuildPhysicalGPTDescriptor(diskGUID, partGUID string) ([]byte, error) {
	diskBytes, err := EncodeWindowsGUID(diskGUID)
	if err != nil {
		return nil, fmt.Errorf("encode GPT disk GUID: %w", err)
	}
	partBytes, err := EncodeWindowsGUID(partGUID)
	if err != nil {
		return nil, fmt.Errorf("encode GPT partition GUID: %w", err)
	}
	buf := make([]byte, bcdPartitionPayloadSize)
	binary.LittleEndian.PutUint32(buf[0x00:0x04], bcdDeviceTypePartition)
	binary.LittleEndian.PutUint32(buf[0x08:0x0C], bcdPartitionPayloadSize)
	copy(buf[0x10:0x20], partBytes[:])
	// [0x20..0x23] Reserved = 0; [0x24..0x27] PartitionStyle = 0 (GPT)
	copy(buf[0x28:0x38], diskBytes[:])
	return buf, nil
}

// BuildPhysicalMBRDescriptor builds the 72-byte (0x48) physical MBR BcdDevicePartitionData payload
// that follows the 16-byte zero parent header inside an 88-byte BCD device/osdevice Element.
func BuildPhysicalMBRDescriptor(diskSig uint32, partOffsetBytes uint64) []byte {
	buf := make([]byte, bcdPartitionPayloadSize)
	binary.LittleEndian.PutUint32(buf[0x00:0x04], bcdDeviceTypePartition)
	binary.LittleEndian.PutUint32(buf[0x08:0x0C], bcdPartitionPayloadSize)
	binary.LittleEndian.PutUint64(buf[0x10:0x18], partOffsetBytes)
	// [0x20..0x23] Reserved = 0; [0x24..0x27] PartitionStyle = 1 (MBR)
	binary.LittleEndian.PutUint32(buf[0x24:0x28], bcdPartitionStyleMBR)
	binary.LittleEndian.PutUint32(buf[0x28:0x2C], diskSig)
	return buf
}

// ReadBCDBootMgrDevice returns the raw REG_BINARY Element bytes of {bootmgr}H00001.
func ReadBCDBootMgrDevice(hive []byte) ([]byte, error) {
	if err := VerifyREGFChecksum(hive); err != nil {
		return nil, err
	}
	elemOff, found, err := resolveREGFPath(hive, "Objects", bcdBootMgrObjectGUID, "Elements", bcdElemAppDevice)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("missing {bootmgr} device element (%s)", bcdElemAppDevice)
	}
	vals, err := readREGFKeyValues(hive, elemOff)
	if err != nil {
		return nil, err
	}
	el, ok := vals["element"]
	if !ok || el.Type != regTypeBinary {
		return nil, fmt.Errorf("{bootmgr} device element (%s) is not REG_BINARY", bcdElemAppDevice)
	}
	return append([]byte(nil), el.Data...), nil
}

// patchBCDBootMgrGPTDevice locates Objects\{bootmgr}\Elements\11000001\Element inside a
// REGF BCD hive and directly updates its 88-byte GPT partition descriptor to (newDisk, newESP).
// This guarantees {bootmgr} always points to the EFI System Partition even if the template
// lacked PlaceholderUEFIESPGUID and carried PlaceholderUEFIPartGUID on {bootmgr}.
func patchBCDBootMgrGPTDevice(hive []byte, newDisk, newESP [16]byte) bool {
	elemOff, found, err := resolveREGFPath(hive, "Objects", bcdBootMgrObjectGUID, "Elements", bcdElemAppDevice)
	if err != nil || !found {
		return false
	}
	nk, err := readREGFCell(hive, elemOff)
	if err != nil || len(nk) < 76 || string(nk[0:2]) != "nk" {
		return false
	}
	numVals := int(binary.LittleEndian.Uint32(nk[36:40]))
	valListOff := binary.LittleEndian.Uint32(nk[40:44])
	if numVals == 0 || valListOff == regfInvalidOffset {
		return false
	}
	valList, err := readREGFCell(hive, valListOff)
	if err != nil || numVals*4 > len(valList) {
		return false
	}
	for i := 0; i < numVals; i++ {
		vkOff := binary.LittleEndian.Uint32(valList[i*4 : i*4+4])
		vk, err := readREGFCell(hive, vkOff)
		if err != nil || len(vk) < 20 || string(vk[0:2]) != "vk" {
			continue
		}
		nameLen := int(binary.LittleEndian.Uint16(vk[2:4]))
		dataLenRaw := binary.LittleEndian.Uint32(vk[4:8])
		dataOff := binary.LittleEndian.Uint32(vk[8:12])
		vType := binary.LittleEndian.Uint32(vk[12:16])
		vFlags := binary.LittleEndian.Uint16(vk[16:18])
		if 20+nameLen > len(vk) || vType != regTypeBinary || dataLenRaw&0x80000000 != 0 || dataOff == regfInvalidOffset {
			continue
		}
		name := decodeREGFName(vk[20:20+nameLen], vFlags&0x0001 != 0)
		if !strings.EqualFold(name, "element") {
			continue
		}
		cellData, err := readREGFCell(hive, dataOff)
		if err != nil || uint64(dataLenRaw) > uint64(len(cellData)) || dataLenRaw != bcdPartitionElemSize {
			return false
		}
		elem := cellData[:dataLenRaw]
		if binary.LittleEndian.Uint32(elem[0x10:0x14]) != bcdDeviceTypePartition ||
			binary.LittleEndian.Uint32(elem[0x34:0x38]) != bcdPartitionStyleGPT {
			return false
		}
		copy(elem[0x20:0x30], newESP[:])
		copy(elem[0x38:0x48], newDisk[:])
		return true
	}
	return false
}
