# Tài nguyên PXE Boot & BCD Templates (`bootassets/`)

Thư mục này chứa toàn bộ bootloader mạng, nhân Linux, initramfs chứa `lan-deploy-agent`, mẫu Windows BCD và tùy chọn ISO WinPE cứu hộ.

## Danh sách file cần có

```text
bootassets/
├── undionly.kpxe           # Bootloader iPXE cho máy Legacy BIOS (MBR)
├── shimx64.efi             # Bootloader ký bởi Microsoft UEFI CA (UEFI Secure Boot)
├── grubx64.efi             # Signed GRUB netboot (grubnetx64.efi.signed đổi tên)
├── vmlinuz                 # Nhân Linux x86_64 đã ký Secure Boot (Debian/Ubuntu)
├── initramfs.cpio.gz       # Hệ thống Alpine Linux tối giản + lan-deploy-agent (~80–120 MB)
├── bcd/
│   ├── bcd_uefi.template   # Mẫu Windows BCD hợp lệ cho UEFI/GPT (tạo 1 lần trên Windows)
│   └── bcd_legacy.template # Mẫu Windows BCD hợp lệ cho Legacy/MBR (tạo 1 lần trên Windows)
└── winpe/                  # (Tùy chọn) Chứa file .iso cứu hộ như NHV Boot / Anhdv Boot
```

## Cách tạo đủ các file trên

### 1. Tải bootloader & kernel (`undionly.kpxe`, `shimx64.efi`, `grubx64.efi`, `vmlinuz`)

Chạy trên Debian/Ubuntu Linux (hoặc WSL2 Ubuntu):

```bash
./scripts/fetch-bootassets.sh
```

### 2. Đóng gói `initramfs.cpio.gz`

Build trước binary `dist/lan-deploy-agent-linux-amd64` rồi chạy:

```bash
./scripts/build-all.sh
./scripts/build-initramfs.sh
```

### 3. Tạo mẫu Windows BCD (`bootassets/bcd/`) — chỉ cần làm 1 lần

Mở **PowerShell (Run as Administrator)** trên máy Windows 10/11 và chạy:

```powershell
.\scripts\generate-bcd-templates.ps1
```

Script tạo 2 đĩa ảo VHD tạm và dùng `bcdedit.exe` chính chủ của Microsoft để sinh ra 2 hive BCD hợp lệ 100% chứa đúng các giá trị giữ chỗ (placeholder) mà `internal/deploy/bcd.go` sẽ vá tự động khi bung máy:

| Mẫu BCD | Tham số giữ chỗ (Placeholder) | Giá trị cố định |
| :--- | :--- | :--- |
| `bcd/bcd_uefi.template` | GPT Disk GUID | `11111111-2222-3333-4444-555555555555` |
| `bcd/bcd_uefi.template` | GPT Partition GUID (ổ `C:`) | `66666666-7777-8888-9999-aaaaaaaaaaaa` |
| `bcd/bcd_legacy.template` | MBR Disk Signature | `0xDEADBEEF` |
| `bcd/bcd_legacy.template` | Partition Start Byte Offset | `0x0000000000100000` (1 MiB = `1048576` bytes) |

### 4. Tùy chọn thêm WinPE cứu hộ (`bootassets/winpe/`)

Nếu muốn có mục boot thủ công vào WinPE để cứu dữ liệu hoặc kiểm tra phần cứng, chỉ cần chép file `.iso` (ví dụ `NHV-BOOT.iso` hoặc `Anhdv_Boot.iso`) vào `bootassets/winpe/`. Menu PXE sẽ tự hiển thị tùy chọn boot WinPE song song với chế độ bung ảnh tự động.
