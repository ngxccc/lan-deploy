#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Generates Microsoft-valid Windows BCD template hives for lan-deploy.

.DESCRIPTION
    Uses official Windows bcdedit.exe against the build host's physical C: partition to emit
    clean 72-byte physical BcdDevicePartitionData descriptors (with zero VHD wrapper), then
    patches those descriptors in-place to the deterministic GPT/MBR placeholders matched by
    internal/deploy/bcd.go and updates the REGF header checksum.

    Generated files:
      - bootassets\bcd\bcd_uefi.template
          * GPT Disk GUID placeholder      : 11111111-2222-3333-4444-555555555555
          * GPT Partition GUID placeholder : 66666666-7777-8888-9999-aaaaaaaaaaaa
      - bootassets\bcd\bcd_legacy.template
          * MBR Disk Signature placeholder : 0xDEADBEEF
          * Partition Start Byte Offset    : 0x0000000000100000 (1 MiB = 1048576 bytes)

.EXAMPLE
    .\scripts\generate-bcd-templates.ps1
#>

[CmdletBinding()]
param(
    [string]$OutputDir = ""
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

# Exact placeholders matching internal/deploy/bcd.go verbatim
$UEFI_DISK_GUID_STR = "11111111-2222-3333-4444-555555555555"
$UEFI_PART_GUID_STR = "66666666-7777-8888-9999-aaaaaaaaaaaa"
$UEFI_ESP_GUID_STR  = "77777777-8888-9999-aaaa-bbbbbbbbbbbb"
$LEGACY_MBR_SIG_U32 = [Convert]::ToUInt32("DEADBEEF", 16)
$LEGACY_PART_OFFSET = [uint64]0x0000000000100000  # 1 MiB = 1048576 bytes

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot  = Split-Path -Parent $ScriptDir
if ([string]::IsNullOrWhiteSpace($OutputDir)) {
    $OutputDir = Join-Path $RepoRoot "bootassets\bcd"
}

New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null

$UefiOut   = Join-Path $OutputDir "bcd_uefi.template"
$LegacyOut = Join-Path $OutputDir "bcd_legacy.template"

function Invoke-NativeCapture {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [Parameter(Mandatory = $true)][string[]]$Arguments
    )
    # Windows PowerShell 5.1 turns native stderr redirected via 2>&1 into a terminating
    # NativeCommandError when $ErrorActionPreference is "Stop". Temporarily switch to
    # "Continue" and inspect $LASTEXITCODE explicitly.
    $prevErrPref = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        $out = & $FilePath @Arguments 2>&1 | Out-String
        $rc = $LASTEXITCODE
    }
    finally {
        $ErrorActionPreference = $prevErrPref
    }
    $global:LASTEXITCODE = 0
    return [PSCustomObject]@{
        ExitCode = $rc
        Output   = $out
    }
}

function Invoke-BcdEdit {
    param([string[]]$Arguments)
    $res = Invoke-NativeCapture -FilePath "bcdedit.exe" -Arguments $Arguments
    if ($res.ExitCode -ne 0) {
        throw "bcdedit $($Arguments -join ' ') failed (exit $($res.ExitCode)):`n$($res.Output)"
    }
    return $res.Output
}

function Remove-BcdTempArtifacts {
    param([string]$BasePath)
    $dir  = Split-Path -Parent $BasePath
    $leaf = Split-Path -Leaf $BasePath
    Get-ChildItem -Path $dir -Force -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -like "$leaf.LOG*" -or $_.Name -like "$leaf*.TM*" -or $_.Name -like "$leaf*.blf" -or $_.Name -like "$leaf*.regtrans-ms" } |
        Remove-Item -Force -ErrorAction SilentlyContinue
}

function Find-BytePattern {
    param(
        [byte[]]$Haystack,
        [byte[]]$Needle
    )
    $count = 0
    $limit = $Haystack.Length - $Needle.Length
    for ($i = 0; $i -le $limit; $i++) {
        $match = $true
        for ($j = 0; $j -lt $Needle.Length; $j++) {
            if ($Haystack[$i + $j] -ne $Needle[$j]) {
                $match = $false
                break
            }
        }
        if ($match) {
            $count++
            $i += $Needle.Length - 1
        }
    }
    return $count
}

function Replace-FixedBytePattern {
    param(
        [byte[]]$Buffer,
        [byte[]]$OldPattern,
        [byte[]]$NewPattern
    )
    if ($OldPattern.Length -ne $NewPattern.Length) {
        throw "Pattern length mismatch ($($OldPattern.Length) vs $($NewPattern.Length))"
    }
    $count = 0
    $limit = $Buffer.Length - $OldPattern.Length
    for ($i = 0; $i -le $limit; $i++) {
        $match = $true
        for ($j = 0; $j -lt $OldPattern.Length; $j++) {
            if ($Buffer[$i + $j] -ne $OldPattern[$j]) {
                $match = $false
                break
            }
        }
        if ($match) {
            [Array]::Copy($NewPattern, 0, $Buffer, $i, $NewPattern.Length)
            $count++
            $i += $OldPattern.Length - 1
        }
    }
    return $count
}

function Update-RegfChecksum {
    param([byte[]]$HiveBytes)
    if ($HiveBytes.Length -lt 512) {
        throw "Invalid REGF hive length: $($HiveBytes.Length)"
    }
    $magic = [System.Text.Encoding]::ASCII.GetString($HiveBytes, 0, 4)
    if ($magic -ne "regf") {
        throw "Invalid REGF magic header: $magic"
    }
    [uint32]$sum = 0
    for ($off = 0; $off -lt 508; $off += 4) {
        $word = [BitConverter]::ToUInt32($HiveBytes, $off)
        $sum = $sum -bxor $word
    }
    if ($sum -eq [Convert]::ToUInt32("FFFFFFFF", 16)) {
        $sum = [Convert]::ToUInt32("FFFFFFFE", 16)
    } elseif ($sum -eq 0) {
        $sum = [uint32]1
    }
    [BitConverter]::GetBytes($sum).CopyTo($HiveBytes, 508)
}

function New-PhysicalGptDescriptorBytes {
    param(
        [string]$DiskGuidStr,
        [string]$PartGuidStr
    )
    # 72-byte (0x48) physical GPT BcdDevicePartitionData payload:
    #   [0x00..0x03] DeviceType = 6 (Partition)
    #   [0x04..0x07] Flags = 0
    #   [0x08..0x0B] Size = 0x48 (72)
    #   [0x0C..0x0F] Reserved = 0
    #   [0x10..0x1F] PartitionGUID (16B mixed-endian)
    #   [0x20..0x27] PartitionType = 0 (GPT)
    #   [0x28..0x37] DiskGUID (16B mixed-endian)
    #   [0x38..0x47] 16 zero bytes
    $buf = New-Object byte[] 72
    [BitConverter]::GetBytes([uint32]6).CopyTo($buf, 0x00)
    [BitConverter]::GetBytes([uint32]0x48).CopyTo($buf, 0x08)
    [Guid]::Parse($PartGuidStr).ToByteArray().CopyTo($buf, 0x10)
    [Guid]::Parse($DiskGuidStr).ToByteArray().CopyTo($buf, 0x28)
    return $buf
}

function Initialize-StoreFromMicrosoftTemplate {
    param([string]$StorePath)
    $msTemplate = Join-Path $env:WINDIR "System32\Config\BCD-Template"
    if (-not (Test-Path $msTemplate)) {
        throw "Microsoft BCD-Template not found at $msTemplate"
    }
    Copy-Item -Force -Path $msTemplate -Destination $StorePath
    Set-ItemProperty -Path $StorePath -Name IsReadOnly -Value $false
    # Remove any {memdiag} device reference so no unpatched host descriptor remains
    Invoke-NativeCapture -FilePath "bcdedit.exe" -Arguments @("/store", $StorePath, "/delete", "{memdiag}", "/f") | Out-Null
}

function Ensure-BootMgrObject {
    param([string]$StorePath)
    $probe = Invoke-NativeCapture -FilePath "bcdedit.exe" -Arguments @("/store", $StorePath, "/enum", "{bootmgr}")
    if ($probe.ExitCode -ne 0) {
        Invoke-BcdEdit @("/store", $StorePath, "/create", "{bootmgr}", "/d", "Windows Boot Manager") | Out-Null
    }
}

function Set-BcdSystemStoreFlags {
    param([string]$StorePath)
    # BcdOpenSystemStore (and Sysprep_Specialize_Bcd / spbcd.dll) rejects any BCD hive
    # whose Description key lacks System=1 / TreatAsSystem=1 with 0xC0000098 (STATUS_FILE_INVALID).
    # Also normalize KeyName to BCD00000000 and clear stale FirmwareModified=1 left by /store edits.
    $mountKey = "HKLM\LANDEPLOY_BCD_TMP"
    if (Test-Path "Registry::$mountKey") {
        Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("unload", $mountKey) | Out-Null
    }

    $loadRes = Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("load", $mountKey, $StorePath)
    if ($loadRes.ExitCode -ne 0) {
        throw "reg load $StorePath failed (exit $($loadRes.ExitCode)): $($loadRes.Output)"
    }
    try {
        $descKey = "$mountKey\Description"
        $r = Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("add", $descKey, "/v", "KeyName", "/t", "REG_SZ", "/d", "BCD00000000", "/f")
        if ($r.ExitCode -ne 0) { throw "reg add KeyName=BCD00000000 failed: $($r.Output)" }
        $r = Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("add", $descKey, "/v", "System", "/t", "REG_DWORD", "/d", "1", "/f")
        if ($r.ExitCode -ne 0) { throw "reg add System=1 failed: $($r.Output)" }
        $r = Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("add", $descKey, "/v", "TreatAsSystem", "/t", "REG_DWORD", "/d", "1", "/f")
        if ($r.ExitCode -ne 0) { throw "reg add TreatAsSystem=1 failed: $($r.Output)" }
        Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("delete", $descKey, "/v", "FirmwareModified", "/f") | Out-Null
    }
    finally {
        [GC]::Collect()
        [GC]::WaitForPendingFinalizers()
        $unloadRes = Invoke-NativeCapture -FilePath "reg.exe" -Arguments @("unload", $mountKey)
        if ($unloadRes.ExitCode -ne 0) {
            throw "reg unload $mountKey failed (exit $($unloadRes.ExitCode)): $($unloadRes.Output)"
        }
    }
}

function Assert-BcdStoreParsesCleanly {
    param([string]$StorePath)
    # Always verify on a temporary copy so bcdedit /store cannot overwrite Description\KeyName
    # (e.g. back to BCD00000001) or re-set FirmwareModified=1 in the final template file.
    $verifyCopy = "$StorePath.verify"
    Remove-Item -Force -ErrorAction SilentlyContinue $verifyCopy
    Remove-BcdTempArtifacts -BasePath $verifyCopy
    Copy-Item -Force -Path $StorePath -Destination $verifyCopy
    try {
        Invoke-BcdEdit @("/store", $verifyCopy, "/enum", "all") | Out-Null
    }
    finally {
        Remove-Item -Force -ErrorAction SilentlyContinue $verifyCopy
        Remove-BcdTempArtifacts -BasePath $verifyCopy
    }
}

function New-PhysicalMbrDescriptorBytes {
    param(
        [uint32]$DiskSigU32,
        [uint64]$PartOffsetBytes
    )
    # 72-byte (0x48) physical MBR BcdDevicePartitionData payload (follows 16-byte zero header in 88-byte Element):
    #   [0x00..0x03] (Element +0x10) DeviceType = 6 (Partition)
    #   [0x04..0x07] (Element +0x14) Flags = 0
    #   [0x08..0x0B] (Element +0x18) Size = 0x48 (72)
    #   [0x0C..0x0F] (Element +0x1C) Reserved = 0
    #   [0x10..0x17] (Element +0x20) Partition start byte offset (8B LE)
    #   [0x18..0x1F] (Element +0x28) zero padding
    #   [0x20..0x23] (Element +0x30) Reserved = 0
    #   [0x24..0x27] (Element +0x34) PartitionStyle = 1 (MBR; 0 = GPT)
    #   [0x28..0x2B] (Element +0x38) MBR Disk Signature (4B LE)
    #   [0x2C..0x47] (Element +0x3C) zero padding
    $buf = New-Object byte[] 72
    [BitConverter]::GetBytes([uint32]6).CopyTo($buf, 0x00)
    [BitConverter]::GetBytes([uint32]0x48).CopyTo($buf, 0x08)
    [BitConverter]::GetBytes($PartOffsetBytes).CopyTo($buf, 0x10)
    [BitConverter]::GetBytes([uint32]1).CopyTo($buf, 0x24)
    [BitConverter]::GetBytes($DiskSigU32).CopyTo($buf, 0x28)
    return $buf
}

try {
    $cPart = Get-Partition -DriveLetter C
    $cDisk = Get-Disk -Number $cPart.DiskNumber
    if ($cDisk.PartitionStyle -eq "GPT") {
        $hostDiskGuid = $cDisk.Guid.Trim('{}')
        $hostPartGuid = $cPart.Guid.Trim('{}')
        $hostDescBytes = New-PhysicalGptDescriptorBytes -DiskGuidStr $hostDiskGuid -PartGuidStr $hostPartGuid
        Write-Host "==> Build host C: is physical GPT (Disk=$hostDiskGuid, Part=$hostPartGuid)" -ForegroundColor DarkGray
    } elseif ($cDisk.PartitionStyle -eq "MBR") {
        $hostSig    = [uint32]$cDisk.Signature
        $hostOffset = [uint64]$cPart.Offset
        $hostDescBytes = New-PhysicalMbrDescriptorBytes -DiskSigU32 $hostSig -PartOffsetBytes $hostOffset
        Write-Host ("==> Build host C: is physical MBR (Sig=0x{0:X8}, Offset=0x{1:X16})" -f $hostSig, $hostOffset) -ForegroundColor DarkGray
    } else {
        throw "Unsupported build host C: partition style: $($cDisk.PartitionStyle)"
    }

    $vhdMarker = [System.Text.Encoding]::Unicode.GetBytes(".vhd")

    # =========================================================================
    # 1. Generate UEFI / GPT BCD Template (bootassets\bcd\bcd_uefi.template)
    # =========================================================================
    Write-Host "==> [1/2] Generating $UefiOut via bcdedit.exe..." -ForegroundColor Cyan
    Remove-Item -Force -ErrorAction SilentlyContinue $UefiOut
    Remove-BcdTempArtifacts -BasePath $UefiOut

    Initialize-StoreFromMicrosoftTemplate -StorePath $UefiOut
    Ensure-BootMgrObject -StorePath $UefiOut
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "device", "partition=C:") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "path", "\EFI\Microsoft\Boot\bootmgfw.efi") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "inherit", "{globalsettings}") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "timeout", "3") | Out-Null
    Remove-BcdTempArtifacts -BasePath $UefiOut

    # Patch {bootmgr} device first so it receives the distinct ESP placeholder GUID
    $uefiBcdBytes = [System.IO.File]::ReadAllBytes($UefiOut)
    $espPlaceholder = New-PhysicalGptDescriptorBytes -DiskGuidStr $UEFI_DISK_GUID_STR -PartGuidStr $UEFI_ESP_GUID_STR
    $espReplaced = Replace-FixedBytePattern -Buffer $uefiBcdBytes -OldPattern $hostDescBytes -NewPattern $espPlaceholder
    if ($espReplaced -ne 1) {
        throw "UEFI BCD {bootmgr} replacement failed: matched $espReplaced host 72-byte device blocks (expected 1)."
    }
    Update-RegfChecksum -HiveBytes $uefiBcdBytes
    [System.IO.File]::WriteAllBytes($UefiOut, $uefiBcdBytes)

    $createOut = Invoke-BcdEdit @("/store", $UefiOut, "/create", "/d", "Windows", "/application", "osloader")
    if ($createOut -notmatch '(\{[0-9a-fA-F-]+\})') {
        throw "Failed to parse OS loader GUID from bcdedit output: $createOut"
    }
    $uefiOsGuid = $Matches[1]

    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "device", "partition=C:") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "osdevice", "partition=C:") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "path", "\Windows\system32\winload.efi") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "systemroot", "\Windows") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "inherit", "{bootloadersettings}") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "nx", "OptIn") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "default", $uefiOsGuid) | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/displayorder", $uefiOsGuid, "/addfirst") | Out-Null
    Remove-BcdTempArtifacts -BasePath $UefiOut
    Set-BcdSystemStoreFlags -StorePath $UefiOut
    Remove-BcdTempArtifacts -BasePath $UefiOut

    $uefiBcdBytes = [System.IO.File]::ReadAllBytes($UefiOut)
    $gptPlaceholder = New-PhysicalGptDescriptorBytes -DiskGuidStr $UEFI_DISK_GUID_STR -PartGuidStr $UEFI_PART_GUID_STR
    $uefiReplaced = Replace-FixedBytePattern -Buffer $uefiBcdBytes -OldPattern $hostDescBytes -NewPattern $gptPlaceholder
    if ($uefiReplaced -lt 2) {
        throw "UEFI BCD replacement failed: matched $uefiReplaced host 72-byte device blocks (expected >=2)."
    }
    Update-RegfChecksum -HiveBytes $uefiBcdBytes
    [System.IO.File]::WriteAllBytes($UefiOut, $uefiBcdBytes)

    # Verify Microsoft bcdedit.exe parses a copy cleanly without mutating Description flags
    Assert-BcdStoreParsesCleanly -StorePath $UefiOut
    $uefiBcdBytes = [System.IO.File]::ReadAllBytes($UefiOut)
    if ((Find-BytePattern -Haystack $uefiBcdBytes -Needle $vhdMarker) -ne 0) {
        throw "UEFI BCD template unexpectedly contains a .vhd device reference."
    }
    $diskGuidHits = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_DISK_GUID_STR).ToByteArray())
    $partGuidHits = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_PART_GUID_STR).ToByteArray())
    $espGuidHits  = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_ESP_GUID_STR).ToByteArray())
    if ($diskGuidHits -lt 3 -or $partGuidHits -lt 2 -or $espGuidHits -lt 1) {
        throw "UEFI BCD binary verification failed (DiskGUID hits=$diskGuidHits, PartGUID hits=$partGuidHits, ESPGUID hits=$espGuidHits)."
    }
    Write-Host "    -> Verified physical GPT UEFI BCD: bootmgr=$espReplaced, osloader=$uefiReplaced, DiskGUID=$diskGuidHits, PartGUID=$partGuidHits, ESPGUID=$espGuidHits" -ForegroundColor Green

    # =========================================================================
    # 2. Generate Legacy / MBR BCD Template (bootassets\bcd\bcd_legacy.template)
    # =========================================================================
    Write-Host ""
    Write-Host "==> [2/2] Generating $LegacyOut via bcdedit.exe..." -ForegroundColor Cyan
    Remove-Item -Force -ErrorAction SilentlyContinue $LegacyOut
    Remove-BcdTempArtifacts -BasePath $LegacyOut

    Initialize-StoreFromMicrosoftTemplate -StorePath $LegacyOut
    Ensure-BootMgrObject -StorePath $LegacyOut
    # BCD-Template carries {bootmgr}\path=\EFI\Microsoft\Boot\bootmgfw.efi on UEFI hosts; clear it for Legacy BIOS.
    Invoke-NativeCapture -FilePath "bcdedit.exe" -Arguments @("/store", $LegacyOut, "/deletevalue", "{bootmgr}", "path") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "device", "partition=C:") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "inherit", "{globalsettings}") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "timeout", "3") | Out-Null

    $createLegOut = Invoke-BcdEdit @("/store", $LegacyOut, "/create", "/d", "Windows", "/application", "osloader")
    if ($createLegOut -notmatch '(\{[0-9a-fA-F-]+\})') {
        throw "Failed to parse Legacy OS loader GUID from bcdedit output: $createLegOut"
    }
    $legOsGuid = $Matches[1]

    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "device", "partition=C:") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "osdevice", "partition=C:") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "path", "\Windows\system32\winload.exe") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "systemroot", "\Windows") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "inherit", "{bootloadersettings}") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "nx", "OptIn") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "default", $legOsGuid) | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/displayorder", $legOsGuid, "/addfirst") | Out-Null
    Remove-BcdTempArtifacts -BasePath $LegacyOut
    Set-BcdSystemStoreFlags -StorePath $LegacyOut
    Remove-BcdTempArtifacts -BasePath $LegacyOut

    $legBcdBytes = [System.IO.File]::ReadAllBytes($LegacyOut)
    $mbrPlaceholder = New-PhysicalMbrDescriptorBytes -DiskSigU32 $LEGACY_MBR_SIG_U32 -PartOffsetBytes $LEGACY_PART_OFFSET
    $legReplaced = Replace-FixedBytePattern -Buffer $legBcdBytes -OldPattern $hostDescBytes -NewPattern $mbrPlaceholder
    if ($legReplaced -lt 3) {
        throw "Legacy BCD replacement failed: matched $legReplaced host 72-byte device blocks (expected >=3)."
    }
    Update-RegfChecksum -HiveBytes $legBcdBytes
    [System.IO.File]::WriteAllBytes($LegacyOut, $legBcdBytes)

    # Verify Microsoft bcdedit.exe parses a copy cleanly without mutating Description flags
    Assert-BcdStoreParsesCleanly -StorePath $LegacyOut
    $legBcdBytes = [System.IO.File]::ReadAllBytes($LegacyOut)
    if ((Find-BytePattern -Haystack $legBcdBytes -Needle $vhdMarker) -ne 0) {
        throw "Legacy BCD template unexpectedly contains a .vhd device reference."
    }
    $sigHits    = Find-BytePattern -Haystack $legBcdBytes -Needle ([BitConverter]::GetBytes($LEGACY_MBR_SIG_U32))
    $offsetHits = Find-BytePattern -Haystack $legBcdBytes -Needle ([BitConverter]::GetBytes($LEGACY_PART_OFFSET))
    if ($sigHits -lt 3 -or $offsetHits -lt 3) {
        throw "Legacy BCD binary verification failed (MBR Sig hits=$sigHits, Offset hits=$offsetHits; expected >=3 each)."
    }
    Write-Host "    -> Verified physical MBR Legacy BCD: replaced=$legReplaced, MBR Signature hits=$sigHits, Start Offset hits=$offsetHits" -ForegroundColor Green

    Write-Host ""
    Write-Host "==> SUCCESS! Both BCD templates are ready in ${OutputDir}:" -ForegroundColor Green
    Get-ChildItem -Path $OutputDir -Filter "bcd_*.template" | Format-Table Name, Length, LastWriteTime -AutoSize
}
finally {
    $global:LASTEXITCODE = 0
}
