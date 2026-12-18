# Windows Post-Install (`postinstall/`)

Thư mục này chứa tài nguyên để máy trạm **tự động cài đầy đủ driver (màn hình/GPU, âm thanh, chipset, mạng LAN/Wi-Fi)**, chạy công cụ **SDIO** và cài **phần mềm/script** ngay lần đầu khởi động vào Windows sau khi bung ảnh.

## Cấu trúc thư mục

- `postinstall/drivers/`: Gói driver Windows (`.zip` hoặc thư mục chứa `.inf`/`.sys`/`.cat`).
- `postinstall/tools/`: Công cụ cài driver BYOB (khuyến nghị **Snappy Driver Installer Origin / SDIO**).
- `postinstall/scripts/`: Script chạy tuần tự trên Windows (`.ps1`, `.cmd`, `.bat`).

## Luồng hoạt động

1. Trong pha Linux PXE, Agent tải binary Windows `lan-deploy.exe` từ máy chủ (`/api/runner/windows/meta` & `/runner/windows/lan-deploy.exe`), xác thực header PE + SHA-256 rồi ghi `lan-deploy.exe` và `manifest.json` (schema v2, kèm gói driver mạng offline `.zip` nếu chọn) vào `C:\ProgramData\LanDeploy\`, sau đó gắn hook chạy trực tiếp `"C:\ProgramData\LanDeploy\lan-deploy.exe" postinstall -base-dir "C:\ProgramData\LanDeploy"`:
   - **`runonce`** *(mặc định)*: ghi khóa `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce\LanDeployPostInstall` bằng `hivexregedit`.
   - **`setupcomplete`**: cài `C:\Windows\Setup\Scripts\SetupComplete.cmd` (bảo toàn script OEM cũ nếu có qua `cmd /c`).
2. Máy trạm chuyển sang **`post_install` (99%)**, giải phóng ngay slot PXE cho máy tiếp theo rồi khởi động vào Windows.
3. Khi vào Windows, `lan-deploy.exe postinstall` (native Go, kiểm tra quyền Administrator bằng Win32 `CheckTokenMembership`) chạy lần lượt:
   - Cài driver mạng offline (`pnputil.exe`), sau đó chờ kết nối LAN tới máy chủ (`/api/snapshot`).
   - Tải và cài gói **Driver Pack** qua HTTP (`pnputil.exe /add-driver *.inf /subdirs /install`, hỗ trợ `.zip` giải nén an toàn chống Zip-Slip hoặc thư mục).
   - Tải và chạy **SDIO** (`SDIO_x64*.exe` ưu tiên, sau đó `SDIO*.exe`, tham số `-autoinstall -autoclose -nologfile -license`) nếu có chọn.
   - Tải và chạy tuần tự các **Scripts** (`.ps1`, `.cmd`, `.bat`).
   - Xóa gói tạm (giữ `C:\ProgramData\LanDeploy\postinstall.log` và `lan-deploy.exe`), tải log lên máy chủ và báo **`completed` (100%)** về Web UI.

> Không commit file driver, `.zip`, `.exe` hay script nội bộ lên Git; `.gitignore` đã bỏ qua toàn bộ nội dung trong `postinstall/*` và chỉ giữ các file `README.md`.
