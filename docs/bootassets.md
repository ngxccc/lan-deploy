# Tài nguyên PXE Boot & BCD Templates (`bootassets/`)

Thư mục `<runtime-dir>/bootassets/` chứa toàn bộ bootloader mạng, nhân Linux, initramfs chứa `lan-deploy` và mẫu Windows BCD.

## Danh sách file cần có

```text
bootassets/
├── undionly.kpxe           # Bootloader iPXE cho máy Legacy BIOS (MBR)
├── ipxe.efi                # Bootloader iPXE cho máy UEFI
├── shimx64.efi             # Bootloader ký bởi Microsoft UEFI CA (UEFI Secure Boot)
├── grubx64.efi             # Signed GRUB netboot (grubnetx64.efi.signed đổi tên)
├── wimboot                 # Bootloader nạp WinPE ISO qua HTTP
├── vmlinuz                 # Nhân Linux x86_64 đã ký Secure Boot (Debian/Ubuntu)
├── initramfs.cpio.gz       # Hệ thống Alpine Linux tối giản + lan-deploy (~80–120 MB)
└── bcd/
    ├── bcd_uefi.template   # Mẫu Windows BCD hợp lệ cho UEFI/GPT (tạo 1 lần trên Windows)
    └── bcd_legacy.template # Mẫu Windows BCD hợp lệ cho Legacy/MBR (tạo 1 lần trên Windows)
```

## Cách tạo đủ các file trên

### 1. Tải bootloader & kernel (`undionly.kpxe`, `ipxe.efi`, `shimx64.efi`, `grubx64.efi`, `vmlinuz`, `wimboot`)

Chạy trên Debian/Ubuntu Linux (hoặc WSL2 Ubuntu):

```bash
./scripts/fetch-bootassets.sh
```

### 2. Đóng gói `initramfs.cpio.gz`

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

Lệnh này sao chép `System32\Config\BCD-Template` và dùng `bcdedit.exe` của Microsoft để sinh 2 hive BCD hợp lệ (không dùng VHD tạm) chứa các giá trị giữ chỗ mà `internal/deploy/bcd.go` tự động vá khi bung máy:

| Mẫu BCD | Tham số giữ chỗ (Placeholder) | Giá trị cố định |
| :--- | :--- | :--- |
| `bcd/bcd_uefi.template` | GPT Disk GUID | `11111111-2222-3333-4444-555555555555` |
| `bcd/bcd_uefi.template` | GPT Partition GUID (ổ `C:`) | `66666666-7777-8888-9999-aaaaaaaaaaaa` |
| `bcd/bcd_legacy.template` | MBR Disk Signature | `0xDEADBEEF` |
| `bcd/bcd_legacy.template` | Partition Start Byte Offset | `0x0000000000100000` (1 MiB = `1048576` bytes) |

### 4. Tùy chọn thêm WinPE cứu hộ (`custom/winpe/`)

Nếu muốn có mục boot thủ công vào WinPE để cứu dữ liệu hoặc kiểm tra phần cứng, chép file `.iso` (ví dụ `NHV-BOOT.iso` hoặc `Anhdv_Boot.iso`) vào `<runtime-dir>/custom/winpe/`. Menu PXE sẽ tự hiển thị tùy chọn boot WinPE song song với chế độ bung ảnh tự động.
