# Tài nguyên PXE Boot & BCD Templates (`bootassets/`)

Thư mục `<runtime-dir>/bootassets/` được phân tách theo vòng đời (xem [ADR-0002](adr/0002-runtime-layout-and-release-manifest.md)):

```text
<runtime-dir>/
├── lan-deploy.exe              # Server binary (hoặc lan-deploy trên Linux)
├── bin/
│   └── lan-deploy-agent.exe    # Windows Agent & Post-Install runner
├── bootassets/
│   ├── pxe/
│   │   ├── undionly.kpxe       # Bootloader iPXE cho máy Legacy BIOS (MBR)
│   │   ├── ipxe.efi            # Bootloader iPXE cho máy UEFI
│   │   ├── shimx64.efi         # Bootloader ký bởi Microsoft UEFI CA (UEFI Secure Boot)
│   │   ├── grubx64.efi         # Signed GRUB netboot (grubnetx64.efi.signed đổi tên)
│   │   └── wimboot             # Bootloader nạp WinPE ISO qua HTTP
│   ├── linux/
│   │   ├── vmlinuz             # Nhân Linux x86_64 đã ký Secure Boot (Debian/Ubuntu)
│   │   └── initramfs.cpio.zst  # Hệ thống Alpine Linux tối giản + lan-deploy (zstd)
│   └── bcd/
│       ├── bcd_uefi.template   # Mẫu Windows BCD hợp lệ cho UEFI/GPT
│       └── bcd_legacy.template # Mẫu Windows BCD hợp lệ cho Legacy/MBR
├── state/
│   ├── config.json             # Cấu hình & admin_pin_hash (không share SMB)
│   └── machines.json           # Danh bạ máy trạm
└── data/
    ├── images/                 # File ảnh deploy (.wim, .esd, .tbi, .img.zst)
    ├── captures/               # Thư mục tạm cho capture (cùng volume với images/)
    ├── uploads/                # File upload từ client/agent
    └── custom/
        ├── plugins/            # TeraByte imagel64 / imagel32
        ├── winpe/              # WinPE rescue ISOs
        └── postinstall/{drivers,tools,scripts}/
```

## Cách tạo đủ các file `bootassets/`

### 1. Tải bootloader & kernel (`pxe/`, `linux/vmlinuz`)

Chạy trên Debian/Ubuntu Linux (hoặc WSL2 Ubuntu):

```bash
./scripts/fetch-bootassets.sh
```

### 2. Đóng gói `bootassets/linux/initramfs.cpio.zst`

Build trước binary `dist/lan-deploy` rồi chạy:

```bash
./scripts/build-all.sh
./scripts/build-initramfs.sh
```

### 3. Tạo mẫu Windows BCD (`bootassets/bcd/`) (chỉ cần làm 1 lần)

Mở **PowerShell (Run as Administrator)** trên máy Windows 10/11 và chạy:

```powershell
go run ./cmd/lan-deploy bcdgen
```

| Mẫu BCD | Tham số giữ chỗ (Placeholder) | Giá trị cố định |
| :--- | :--- | :--- |
| `bcd/bcd_uefi.template` | GPT Disk GUID | `11111111-2222-3333-4444-555555555555` |
| `bcd/bcd_uefi.template` | GPT Partition GUID (ổ `C:`) | `66666666-7777-8888-9999-aaaaaaaaaaaa` |
| `bcd/bcd_legacy.template` | MBR Disk Signature | `0xDEADBEEF` |
| `bcd/bcd_legacy.template` | Partition Start Byte Offset | `0x0000000000100000` (1 MiB = `1048576` bytes) |

### 4. Tùy chọn thêm WinPE cứu hộ (`data/custom/winpe/`)

Chép file `.iso` (ví dụ `NHV-BOOT.iso` hoặc `Anhdv_Boot.iso`) vào `<runtime-dir>/data/custom/winpe/`. Menu PXE sẽ tự hiển thị tùy chọn boot WinPE song song với chế độ bung ảnh tự động.
