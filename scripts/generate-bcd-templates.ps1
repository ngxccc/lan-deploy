#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Generates Microsoft-valid Windows BCD template hives for lan-deploy (one-time Windows setup).

.DESCRIPTION
    Creates two temporary 64 MB fixed VHD virtual disks using native Windows diskpart, sets exact
    deterministic identifiers matching internal/deploy/bcd.go, uses official Windows bcdedit.exe to
    generate clean binary BCD hives, verifies the exact placeholder bytes inside both hives, and
    detaches + removes all temporary files cleanly.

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
$LEGACY_MBR_SIG_HEX = "DEADBEEF"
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

$TempDir   = Join-Path $env:TEMP ("lan-deploy-bcd-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $TempDir | Out-Null

$UefiVhd   = Join-Path $TempDir "temp_uefi_gpt.vhd"
$LegacyVhd = Join-Path $TempDir "temp_legacy_mbr.vhd"

function Get-FreeDriveLetter {
    param([string[]]$Exclude = @())
    $used = (Get-PSDrive -PSProvider FileSystem).Name + $Exclude
    foreach ($letter in @('Z','Y','X','W','V','U','T','S','R','Q','P','O','N','M')) {
        if ($used -notcontains $letter) {
            return $letter
        }
    }
    throw "No free drive letter available to mount temporary VHD."
}

function Invoke-DiskPart {
    param([string[]]$Commands)
    $dpScript = Join-Path $TempDir ("dp_" + [Guid]::NewGuid().ToString("N") + ".txt")
    Set-Content -Path $dpScript -Value ($Commands -join "`r`n") -Encoding ASCII
    $output = & diskpart.exe /s $dpScript 2>&1
    $code = $LASTEXITCODE
    Remove-Item -Force -ErrorAction SilentlyContinue $dpScript
    if ($code -ne 0) {
        throw "diskpart failed (exit $code):`n$($output -join "`n")"
    }
    return $output
}

function Invoke-BcdEdit {
    param([string[]]$Arguments)
    $output = & bcdedit.exe @Arguments 2>&1
    $code = $LASTEXITCODE
    if ($code -ne 0) {
        throw "bcdedit.exe $($Arguments -join ' ') failed (exit $code):`n$($output -join "`n")"
    }
    return ($output -join "`n")
}

function Get-Crc32 {
    param([byte[]]$Data)
    [uint32[]]$table = New-Object uint32[] 256
    for ([uint32]$i = 0; $i -lt 256; $i++) {
        [uint32]$c = $i
        for ($j = 0; $j -lt 8; $j++) {
            if (($c -band 1) -ne 0) {
                $c = [uint32]([Convert]::ToUInt32("EDB88320", 16) -bxor ($c -shr 1))
            } else {
                $c = [uint32]($c -shr 1)
            }
        }
        $table[$i] = $c
    }
    [uint32]$crc = [Convert]::ToUInt32("FFFFFFFF", 16)
    foreach ($b in $Data) {
        $crc = [uint32]($table[($crc -bxor $b) -band 0xFF] -bxor ($crc -shr 8))
    }
    return [uint32]($crc -bxor [Convert]::ToUInt32("FFFFFFFF", 16))
}

function Patch-FixedVhdGptPartitionGuid {
    <#
    Patches the Unique Partition GUID of the Microsoft Basic Data partition inside a detached
    fixed .vhd image (both Primary GPT and Backup GPT) and recalculates GPT CRC32 headers.
    #>
    param(
        [string]$VhdPath,
        [string]$TargetPartGuidStr
    )

    $basicDataTypeBytes = ([Guid]::Parse("ebd0a0a2-b9e5-4433-87c0-68b6b72699c7")).ToByteArray()
    $targetGuidBytes    = ([Guid]::Parse($TargetPartGuidStr)).ToByteArray()

    $bytes = [System.IO.File]::ReadAllBytes($VhdPath)
    if ($bytes.Length -lt 1048576) {
        throw "Unexpected VHD size: $($bytes.Length)"
    }

    # Verify fixed VHD footer ("conectix") in last 512 bytes
    $footerSig = [System.Text.Encoding]::ASCII.GetString($bytes, $bytes.Length - 512, 8)
    if ($footerSig -ne "conectix") {
        throw "Expected fixed VHD footer 'conectix', found '$footerSig'."
    }

    $diskBytesLen = $bytes.Length - 512
    $lastLba      = [int64]($diskBytesLen / 512) - 1
    $headerOffsets = @(512, ($lastLba * 512))

    $patchedHeaders = 0
    foreach ($hdrOff in $headerOffsets) {
        $sig = [System.Text.Encoding]::ASCII.GetString($bytes, $hdrOff, 8)
        if ($sig -ne "EFI PART") {
            throw "Invalid GPT header signature at offset ${hdrOff}: '$sig'"
        }

        $hdrSize   = [BitConverter]::ToUInt32($bytes, $hdrOff + 12)
        $partLba   = [BitConverter]::ToUInt64($bytes, $hdrOff + 72)
        $numParts  = [BitConverter]::ToUInt32($bytes, $hdrOff + 80)
        $entrySize = [BitConverter]::ToUInt32($bytes, $hdrOff + 84)

        $partArrayOff = [int64]($partLba * 512)
        $partArrayLen = [int]($numParts * $entrySize)
        $foundBasicData = $false

        for ($idx = 0; $idx -lt $numParts; $idx++) {
            $eOff = $partArrayOff + ($idx * $entrySize)
            $match = $true
            for ($k = 0; $k -lt 16; $k++) {
                if ($bytes[$eOff + $k] -ne $basicDataTypeBytes[$k]) {
                    $match = $false
                    break
                }
            }
            if ($match) {
                [Array]::Copy($targetGuidBytes, 0, $bytes, $eOff + 16, 16)
                $foundBasicData = $true
                break
            }
        }

        if (-not $foundBasicData) {
            throw "Could not find Basic Data Partition entry in GPT at header offset $hdrOff."
        }

        # Recalculate Partition Entry Array CRC32 (header offset 88)
        $partArrayBuf = New-Object byte[] $partArrayLen
        [Array]::Copy($bytes, $partArrayOff, $partArrayBuf, 0, $partArrayLen)
        $partCrc = Get-Crc32 -Data $partArrayBuf
        [Array]::Copy([BitConverter]::GetBytes($partCrc), 0, $bytes, $hdrOff + 88, 4)

        # Recalculate GPT Header CRC32 (header offset 16, zeroed during calculation)
        $hdrBuf = New-Object byte[] $hdrSize
        [Array]::Copy($bytes, $hdrOff, $hdrBuf, 0, $hdrSize)
        $hdrBuf[16] = 0; $hdrBuf[17] = 0; $hdrBuf[18] = 0; $hdrBuf[19] = 0
        $hdrCrc = Get-Crc32 -Data $hdrBuf
        [Array]::Copy([BitConverter]::GetBytes($hdrCrc), 0, $bytes, $hdrOff + 16, 4)

        $patchedHeaders++
    }

    if ($patchedHeaders -ne 2) {
        throw "Expected to patch both Primary and Backup GPT headers."
    }

    [System.IO.File]::WriteAllBytes($VhdPath, $bytes)
}

function Find-BytePattern {
    param(
        [byte[]]$Haystack,
        [byte[]]$Needle
    )
    $count = 0
    for ($i = 0; $i -le ($Haystack.Length - $Needle.Length); $i++) {
        $ok = $true
        for ($j = 0; $j -lt $Needle.Length; $j++) {
            if ($Haystack[$i + $j] -ne $Needle[$j]) {
                $ok = $false
                break
            }
        }
        if ($ok) { $count++ }
    }
    return $count
}

function Remove-BcdTempArtifacts {
    param([string]$BasePath)
    $leaf = Split-Path -Leaf $BasePath
    Get-ChildItem -Force -Path (Split-Path -Parent $BasePath) -ErrorAction SilentlyContinue |
        Where-Object { $_.Name.StartsWith("$leaf.", [System.StringComparison]::OrdinalIgnoreCase) } |
        Remove-Item -Force -ErrorAction SilentlyContinue
}

function Detach-VhdSafe {
    param([string]$VhdPath)
    if (Test-Path $VhdPath) {
        try {
            Invoke-DiskPart @(
                "select vdisk file=`"$VhdPath`"",
                "detach vdisk"
            ) | Out-Null
        } catch {
            # Ignore if already detached and reset native exit code
            $global:LASTEXITCODE = 0
        }
    }
}

try {
    # =========================================================================
    # 1. Generate UEFI / GPT BCD Template (bootassets\bcd\bcd_uefi.template)
    # =========================================================================
    Write-Host "==> [1/2] Creating temporary GPT VHD for UEFI BCD template..." -ForegroundColor Cyan
    $UefiDrive = Get-FreeDriveLetter

    Invoke-DiskPart @(
        "create vdisk file=`"$UefiVhd`" maximum=128 type=fixed",
        "select vdisk file=`"$UefiVhd`"",
        "attach vdisk",
        "convert gpt",
        "uniqueid disk id=$UEFI_DISK_GUID_STR",
        "create partition efi size=40",
        "format fs=fat32 quick label=ESP",
        "create partition primary",
        "format fs=ntfs quick label=WIN_TPL",
        "detach vdisk"
    ) | Out-Null

    Write-Host "    -> Patching GPT Windows Partition Unique GUID to $UEFI_PART_GUID_STR..."
    Patch-FixedVhdGptPartitionGuid -VhdPath $UefiVhd -TargetPartGuidStr $UEFI_PART_GUID_STR

    Write-Host "    -> Re-attaching GPT VHD as drive ${UefiDrive}:..."
    Invoke-DiskPart @(
        "select vdisk file=`"$UefiVhd`"",
        "attach vdisk",
        "select partition 2",
        "assign letter=$UefiDrive"
    ) | Out-Null

    Start-Sleep -Seconds 2

    # Verify Windows sees the exact Disk GUID and Partition GUID
    $uefiPartObj = Get-Partition -DriveLetter $UefiDrive
    $uefiDiskObj = Get-Disk -Number $uefiPartObj.DiskNumber
    $actualDiskGuid = $uefiDiskObj.Guid.Trim('{}').ToLowerInvariant()
    $actualPartGuid = $uefiPartObj.Guid.Trim('{}').ToLowerInvariant()

    if ($actualDiskGuid -ne $UEFI_DISK_GUID_STR.ToLowerInvariant()) {
        throw "UEFI Disk GUID mismatch: expected $UEFI_DISK_GUID_STR, got $actualDiskGuid"
    }
    if ($actualPartGuid -ne $UEFI_PART_GUID_STR.ToLowerInvariant()) {
        throw "UEFI Partition GUID mismatch: expected $UEFI_PART_GUID_STR, got $actualPartGuid"
    }
    Write-Host "    -> Verified GPT Disk GUID=$actualDiskGuid, Partition GUID=$actualPartGuid" -ForegroundColor Green

    Remove-Item -Force -ErrorAction SilentlyContinue $UefiOut
    Remove-BcdTempArtifacts -BasePath $UefiOut

    Write-Host "    -> Generating $UefiOut via bcdedit.exe..."
    Invoke-BcdEdit @("/createstore", $UefiOut) | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/create", "{bootmgr}", "/d", "Windows Boot Manager") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "device", "boot") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "path", "\EFI\Microsoft\Boot\bootmgfw.efi") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "timeout", "3") | Out-Null

    $createOut = Invoke-BcdEdit @("/store", $UefiOut, "/create", "/d", "Windows", "/application", "osloader")
    if ($createOut -notmatch '(\{[0-9a-fA-F-]+\})') {
        throw "Failed to parse OS loader GUID from bcdedit output: $createOut"
    }
    $uefiOsGuid = $Matches[1]

    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "device", "partition=${UefiDrive}:") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "osdevice", "partition=${UefiDrive}:") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "path", "\Windows\system32\winload.efi") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "systemroot", "\Windows") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "nx", "OptIn") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "default", $uefiOsGuid) | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/displayorder", $uefiOsGuid, "/addfirst") | Out-Null

    Detach-VhdSafe -VhdPath $UefiVhd
    Remove-BcdTempArtifacts -BasePath $UefiOut

    # Binary verification of UEFI BCD template
    $uefiBcdBytes  = [System.IO.File]::ReadAllBytes($UefiOut)
    $diskGuidHits  = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_DISK_GUID_STR).ToByteArray())
    $partGuidHits  = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_PART_GUID_STR).ToByteArray())
    if ($diskGuidHits -lt 2 -or $partGuidHits -lt 2) {
        throw "UEFI BCD binary verification failed (DiskGUID hits=$diskGuidHits, PartGUID hits=$partGuidHits; expected >=2 each)."
    }
    Write-Host "    -> Verified UEFI BCD binary: DiskGUID hits=$diskGuidHits, PartGUID hits=$partGuidHits" -ForegroundColor Green

    # =========================================================================
    # 2. Generate Legacy / MBR BCD Template (bootassets\bcd\bcd_legacy.template)
    # =========================================================================
    Write-Host ""
    Write-Host "==> [2/2] Creating temporary MBR VHD for Legacy BCD template..." -ForegroundColor Cyan
    $LegacyDrive = Get-FreeDriveLetter

    # offset=1024 (in KiB) = 1 MiB = 1048576 bytes = 0x0000000000100000
    Invoke-DiskPart @(
        "create vdisk file=`"$LegacyVhd`" maximum=64 type=fixed",
        "select vdisk file=`"$LegacyVhd`"",
        "attach vdisk",
        "convert mbr",
        "uniqueid disk id=$LEGACY_MBR_SIG_HEX",
        "create partition primary offset=1024",
        "active",
        "format fs=ntfs quick label=WIN_MBR",
        "assign letter=$LegacyDrive"
    ) | Out-Null

    Start-Sleep -Seconds 2

    # Verify Windows sees exact MBR Disk Signature 0xDEADBEEF and 1 MiB Partition Offset
    $legPartObj = Get-Partition -DriveLetter $LegacyDrive
    $legDiskObj = Get-Disk -Number $legPartObj.DiskNumber
    if ([uint32]$legDiskObj.Signature -ne $LEGACY_MBR_SIG_U32) {
        throw ("Legacy MBR Signature mismatch: expected 0x{0:X8}, got 0x{1:X8}" -f $LEGACY_MBR_SIG_U32, [uint32]$legDiskObj.Signature)
    }
    if ([uint64]$legPartObj.Offset -ne $LEGACY_PART_OFFSET) {
        throw ("Legacy Partition Offset mismatch: expected 0x{0:X16}, got 0x{1:X16}" -f $LEGACY_PART_OFFSET, [uint64]$legPartObj.Offset)
    }
    Write-Host ("    -> Verified MBR Signature=0x{0:X8}, Partition Offset=0x{1:X16} ({2} bytes)" -f $legDiskObj.Signature, $legPartObj.Offset, $legPartObj.Offset) -ForegroundColor Green

    Remove-Item -Force -ErrorAction SilentlyContinue $LegacyOut
    Remove-BcdTempArtifacts -BasePath $LegacyOut

    Write-Host "    -> Generating $LegacyOut via bcdedit.exe..."
    Invoke-BcdEdit @("/createstore", $LegacyOut) | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/create", "{bootmgr}", "/d", "Windows Boot Manager") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "device", "partition=${LegacyDrive}:") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "timeout", "3") | Out-Null

    $createLegOut = Invoke-BcdEdit @("/store", $LegacyOut, "/create", "/d", "Windows", "/application", "osloader")
    if ($createLegOut -notmatch '(\{[0-9a-fA-F-]+\})') {
        throw "Failed to parse Legacy OS loader GUID from bcdedit output: $createLegOut"
    }
    $legOsGuid = $Matches[1]

    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "device", "partition=${LegacyDrive}:") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "osdevice", "partition=${LegacyDrive}:") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "path", "\Windows\system32\winload.exe") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "systemroot", "\Windows") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "nx", "OptIn") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "default", $legOsGuid) | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/displayorder", $legOsGuid, "/addfirst") | Out-Null

    Detach-VhdSafe -VhdPath $LegacyVhd
    Remove-BcdTempArtifacts -BasePath $LegacyOut

    # Binary verification of Legacy BCD template (little-endian 0xDEADBEEF and 0x0000000000100000)
    $legBcdBytes  = [System.IO.File]::ReadAllBytes($LegacyOut)
    $sigHits      = Find-BytePattern -Haystack $legBcdBytes -Needle ([BitConverter]::GetBytes($LEGACY_MBR_SIG_U32))
    $offsetHits   = Find-BytePattern -Haystack $legBcdBytes -Needle ([BitConverter]::GetBytes($LEGACY_PART_OFFSET))
    if ($sigHits -lt 2 -or $offsetHits -lt 2) {
        throw "Legacy BCD binary verification failed (MBR Sig hits=$sigHits, Offset hits=$offsetHits; expected >=2 each)."
    }
    Write-Host "    -> Verified Legacy BCD binary: MBR Signature hits=$sigHits, Start Offset hits=$offsetHits" -ForegroundColor Green

    Write-Host ""
    Write-Host "==> SUCCESS! Both BCD templates are ready in ${OutputDir}:" -ForegroundColor Green
    Get-ChildItem -Path $OutputDir -Filter "bcd_*.template" | Format-Table Name, Length, LastWriteTime -AutoSize
}
finally {
    Write-Host "==> Cleaning up temporary VHDs..." -ForegroundColor DarkGray
    Detach-VhdSafe -VhdPath $UefiVhd
    Detach-VhdSafe -VhdPath $LegacyVhd
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $TempDir
    $global:LASTEXITCODE = 0
}
