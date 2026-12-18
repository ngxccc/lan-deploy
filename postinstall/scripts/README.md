# Windows Post-Install Installers & Scripts (`postinstall/scripts/`)

Server **tự động quét** toàn bộ tệp hợp lệ đặt trong thư mục này và hiển thị lên Web UI để bạn tick chọn chạy tuần tự (quyền Administrator) ngay khi máy trạm vào Windows.

## Không cần viết script cho 2 trường hợp phổ biến

1. **Tác vụ hệ thống phòng máy tích hợp sẵn (Built-in Tasks):**
   Tick trực tiếp trên Web UI mà không cần viết `.ps1`/`.cmd`:
   - Tắt Sleep & Hibernate (`power_lab_no_sleep`)
   - Tắt Fast Startup để tránh lỗi NTFS dirty khi bung ảnh PXE (`disable_fast_startup`)
   - Múi giờ Việt Nam UTC+7 & đồng bộ giờ (`timezone_vn_ntp`)
   - Bật Remote Desktop + mở Firewall TCP 3389 (`enable_rdp`)
   - Dọn tệp tạm Windows `%TEMP%` (`cleanup_temp`)

2. **Bộ cài phần mềm `.msi` thả trực tiếp (Zero-Script Silent Install):**
   Chỉ cần chép tệp `.msi` (ví dụ `7z2408-x64.msi`, `GoogleChromeStandaloneEnterprise64.msi`, `VLC.msi`...) vào thư mục này. `lan-deploy.exe postinstall` tự động tải và chạy cài đặt im lặng:
   `msiexec.exe /i "<file.msi>" /qn /norestart` (tự nhận mã `0` thành công và `3010`/`1641` cần reboot).

## Script tùy chỉnh (khi cần cài `.exe` có tham số riêng)

- `.ps1` (PowerShell 5.1+, chạy với `-NoProfile -NonInteractive -ExecutionPolicy Bypass`)
- `.cmd` / `.bat` (chạy qua `cmd.exe /d /c call`)

Đặt tiền tố số để kiểm soát thứ tự chạy trên Web UI, ví dụ:

- `01-7zip.msi`: Tự động cài im lặng không cần viết script.
- `02-install-custom-exe.ps1`: Chạy bộ cài `.exe` nội bộ cần tham số riêng (ví dụ `/S` hoặc `/VERYSILENT`).
