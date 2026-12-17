#Requires -RunAsAdministrator
<#
.SYNOPSIS
    Generates Microsoft-valid Windows BCD template hives for lan-deploy.

.DESCRIPTION
    Uses official Windows bcdedit.exe to create clean UEFI and Legacy BCD stores, then writes
    exact 88-byte physical BcdDevicePartitionData elements (GPT or MBR, without any VHD wrapper)
    matching the placeholders in internal/deploy/bcd.go.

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

function Invoke-BcdEdit {
    param([string[]]$Arguments)
    $out = & bcdedit.exe @Arguments 2>&1 | Out-String
    if ($LASTEXITCODE -ne 0) {
        throw "bcdedit $($Arguments -join ' ') failed (exit $LASTEXITCODE):`n$out"
    }
    return $out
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

function New-PhysicalGptDeviceBytes {
    param(
        [string]$DiskGuidStr,
        [string]$PartGuidStr
    )
    # 88-byte BcdDevicePartitionData (16B null parent + 72B partition descriptor):
    #   [0x00..0x0F] 16 zero bytes
    #   [0x10..0x13] DeviceType = 6 (Partition)
    #   [0x14..0x17] Flags = 0
    #   [0x18..0x1B] DataSize = 0x48 (72)
    #   [0x1C..0x1F] Reserved = 0
    #   [0x20..0x2F] PartitionGUID (16B mixed-endian)
    #   [0x30..0x37] PartitionType = 0 (GPT)
    #   [0x38..0x47] DiskGUID (16B mixed-endian)
    #   [0x48..0x57] 16 zero bytes
    $buf = New-Object byte[] 88
    [BitConverter]::GetBytes([uint32]6).CopyTo($buf, 0x10)
    [BitConverter]::GetBytes([uint32]0x48).CopyTo($buf, 0x18)
    [Guid]::Parse($PartGuidStr).ToByteArray().CopyTo($buf, 0x20)
    [Guid]::Parse($DiskGuidStr).ToByteArray().CopyTo($buf, 0x38)
    return $buf
}

function New-PhysicalMbrDeviceBytes {
    param(
        [uint32]$DiskSigU32,
        [uint64]$PartOffsetBytes
    )
    # 88-byte BcdDevicePartitionData for MBR:
    #   [0x00..0x0F] 16 zero bytes
    #   [0x10..0x13] DeviceType = 6 (Partition)
    #   [0x14..0x17] Flags = 0
    #   [0x18..0x1B] DataSize = 0x48 (72)
    #   [0x1C..0x1F] Reserved = 0
    #   [0x20..0x27] Partition start byte offset (8B LE)
    #   [0x30..0x37] PartitionType = 1 (MBR)
    #   [0x38..0x3B] MBR Disk Signature (4B LE)
    $buf = New-Object byte[] 88
    [BitConverter]::GetBytes([uint32]6).CopyTo($buf, 0x10)
    [BitConverter]::GetBytes([uint32]0x48).CopyTo($buf, 0x18)
    [BitConverter]::GetBytes($PartOffsetBytes).CopyTo($buf, 0x20)
    [BitConverter]::GetBytes([uint32]1).CopyTo($buf, 0x30)
    [BitConverter]::GetBytes($DiskSigU32).CopyTo($buf, 0x38)
    return $buf
}

function Set-BcdPartitionElements {
    param(
        [string]$StorePath,
        [string]$OsGuid,
        [byte[]]$DeviceBytes
    )
    $mountName = "LANDEPLOY_BCD_" + [Guid]::NewGuid().ToString("N").Substring(0, 8)
    $loadOut = & reg.exe load "HKLM\$mountName" $StorePath 2>&1 | Out-String
    if ($LASTEXITCODE -ne 0) {
        throw "reg load HKLM\$mountName failed: $loadOut"
    }
    try {
        $reg = [Microsoft.Win32.Registry]::LocalMachine
        foreach ($elemId in @("11000001", "21000001")) {
            $subPath = "$mountName\Objects\$OsGuid\Elements\$elemId"
            $key = $reg.CreateSubKey($subPath, [Microsoft.Win32.RegistryKeyPermissionCheck]::ReadWriteSubTree)
            if ($null -eq $key) {
                throw "Failed to open/create BCD registry key HKLM\$subPath"
            }
            try {
                $key.SetValue("Element", $DeviceBytes, [Microsoft.Win32.RegistryValueKind]::Binary)
            }
            finally {
                $key.Close()
            }
        }
    }
    finally {
        [GC]::Collect()
        [GC]::WaitForPendingFinalizers()
        $unloadOut = & reg.exe unload "HKLM\$mountName" 2>&1 | Out-String
        if ($LASTEXITCODE -ne 0) {
            throw "reg unload HKLM\$mountName failed: $unloadOut"
        }
    }
}

try {
    # =========================================================================
    # 1. Generate UEFI / GPT BCD Template (bootassets\bcd\bcd_uefi.template)
    # =========================================================================
    Write-Host "==> [1/2] Generating $UefiOut via bcdedit.exe..." -ForegroundColor Cyan
    Remove-Item -Force -ErrorAction SilentlyContinue $UefiOut
    Remove-BcdTempArtifacts -BasePath $UefiOut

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

    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "path", "\Windows\system32\winload.efi") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "systemroot", "\Windows") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", $uefiOsGuid, "nx", "OptIn") | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/set", "{bootmgr}", "default", $uefiOsGuid) | Out-Null
    Invoke-BcdEdit @("/store", $UefiOut, "/displayorder", $uefiOsGuid, "/addfirst") | Out-Null

    $gptDevBytes = New-PhysicalGptDeviceBytes -DiskGuidStr $UEFI_DISK_GUID_STR -PartGuidStr $UEFI_PART_GUID_STR
    Set-BcdPartitionElements -StorePath $UefiOut -OsGuid $uefiOsGuid -DeviceBytes $gptDevBytes
    Remove-BcdTempArtifacts -BasePath $UefiOut

    # Binary verification of UEFI BCD template
    $uefiBcdBytes = [System.IO.File]::ReadAllBytes($UefiOut)
    $vhdMarker    = [System.Text.Encoding]::Unicode.GetBytes(".vhd")
    if ((Find-BytePattern -Haystack $uefiBcdBytes -Needle $vhdMarker) -ne 0) {
        throw "UEFI BCD template unexpectedly contains a .vhd device reference."
    }
    $diskGuidHits = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_DISK_GUID_STR).ToByteArray())
    $partGuidHits = Find-BytePattern -Haystack $uefiBcdBytes -Needle ([Guid]::Parse($UEFI_PART_GUID_STR).ToByteArray())
    if ($diskGuidHits -lt 2 -or $partGuidHits -lt 2) {
        throw "UEFI BCD binary verification failed (DiskGUID hits=$diskGuidHits, PartGUID hits=$partGuidHits; expected >=2 each)."
    }
    Write-Host "    -> Verified physical GPT UEFI BCD: DiskGUID hits=$diskGuidHits, PartGUID hits=$partGuidHits" -ForegroundColor Green

    # =========================================================================
    # 2. Generate Legacy / MBR BCD Template (bootassets\bcd\bcd_legacy.template)
    # =========================================================================
    Write-Host ""
    Write-Host "==> [2/2] Generating $LegacyOut via bcdedit.exe..." -ForegroundColor Cyan
    Remove-Item -Force -ErrorAction SilentlyContinue $LegacyOut
    Remove-BcdTempArtifacts -BasePath $LegacyOut

    Invoke-BcdEdit @("/createstore", $LegacyOut) | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/create", "{bootmgr}", "/d", "Windows Boot Manager") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "device", "boot") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "timeout", "3") | Out-Null

    $createLegOut = Invoke-BcdEdit @("/store", $LegacyOut, "/create", "/d", "Windows", "/application", "osloader")
    if ($createLegOut -notmatch '(\{[0-9a-fA-F-]+\})') {
        throw "Failed to parse Legacy OS loader GUID from bcdedit output: $createLegOut"
    }
    $legOsGuid = $Matches[1]

    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "path", "\Windows\system32\winload.exe") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "systemroot", "\Windows") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "locale", "en-US") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", $legOsGuid, "nx", "OptIn") | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/set", "{bootmgr}", "default", $legOsGuid) | Out-Null
    Invoke-BcdEdit @("/store", $LegacyOut, "/displayorder", $legOsGuid, "/addfirst") | Out-Null

    $mbrDevBytes = New-PhysicalMbrDeviceBytes -DiskSigU32 $LEGACY_MBR_SIG_U32 -PartOffsetBytes $LEGACY_PART_OFFSET
    Set-BcdPartitionElements -StorePath $LegacyOut -OsGuid $legOsGuid -DeviceBytes $mbrDevBytes
    Remove-BcdTempArtifacts -BasePath $LegacyOut

    # Binary verification of Legacy BCD template
    $legBcdBytes = [System.IO.File]::ReadAllBytes($LegacyOut)
    if ((Find-BytePattern -Haystack $legBcdBytes -Needle $vhdMarker) -ne 0) {
        throw "Legacy BCD template unexpectedly contains a .vhd device reference."
    }
    $sigHits    = Find-BytePattern -Haystack $legBcdBytes -Needle ([BitConverter]::GetBytes($LEGACY_MBR_SIG_U32))
    $offsetHits = Find-BytePattern -Haystack $legBcdBytes -Needle ([BitConverter]::GetBytes($LEGACY_PART_OFFSET))
    if ($sigHits -lt 2 -or $offsetHits -lt 2) {
        throw "Legacy BCD binary verification failed (MBR Sig hits=$sigHits, Offset hits=$offsetHits; expected >=2 each)."
    }
    Write-Host "    -> Verified physical MBR Legacy BCD: MBR Signature hits=$sigHits, Start Offset hits=$offsetHits" -ForegroundColor Green

    Write-Host ""
    Write-Host "==> SUCCESS! Both BCD templates are ready in ${OutputDir}:" -ForegroundColor Green
    Get-ChildItem -Path $OutputDir -Filter "bcd_*.template" | Format-Table Name, Length, LastWriteTime -AutoSize
}
finally {
    $global:LASTEXITCODE = 0
}
