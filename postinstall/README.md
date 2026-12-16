# Windows Post-Install (`postinstall/`)

Thư mục này chứa tài nguyên để máy trạm **tự động cài đầy đủ driver (màn hình/GPU, âm thanh, chipset, mạng LAN/Wi-Fi)**, chạy công cụ **SDIO** và cài **phần mềm/script** ngay lần đầu khởi động vào Windows sau khi bung ảnh.

## Cấu trúc thư mục

- `postinstall/drivers/` — Gói driver Windows (`.zip` hoặc thư mục chứa `.inf`/`.sys`/`.cat`).
- `postinstall/tools/` — Công cụ cài driver BYOB (khuyến nghị **Snappy Driver Installer Origin — SDIO**).
- `postinstall/scripts/` — Script chạy tuần tự trên Windows (`.ps1`, `.cmd`, `.bat`).

## Luồng hoạt động

1. Trong pha Linux PXE, Agent ghi `manifest.json`, `postinstall.ps1`, `postinstall.cmd` (và giải nén gói driver mạng offline `.zip` nếu được chọn) vào `C:\ProgramData\LanDeploy\`, sau đó gắn hook:
   - **`runonce`** *(mặc định)*: ghi khóa `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce\LanDeployPostInstall` bằng `hivexregedit`.
   - **`setupcomplete`**: cài `C:\Windows\Setup\Scripts\SetupComplete.cmd` (bảo toàn script OEM cũ nếu có).
2. Máy trạm chuyển sang trạng thái **`post_install` (99%)** — lập tức giải phóng slot PXE cho máy tiếp theo trong hàng đợi — rồi khởi động lại vào Windows.
3. Khi vào Windows, `postinstall.ps1` chạy lần lượt:
   - Cài driver mạng offline trước (`pnputil.exe`) → đợi kết nối LAN tới máy chủ.
   - Tải & cài gói **Driver Pack** qua HTTP (`pnputil.exe /add-driver *.inf /subdirs /install`).
   - Tải & chạy **SDIO** (`SDIO*.exe -autoinstall -autoclose -nologfile -license`) nếu có chọn.
   - Tải & chạy tuần tự các **Scripts** (`.ps1`, `.cmd`, `.bat`).
   - Xóa file cài đặt tạm (chỉ giữ `C:\ProgramData\LanDeploy\postinstall.log`) và báo **`completed` (100%)** về Web UI.

> Không commit file driver, `.zip`, `.exe` hay script nội bộ lên Git — `.gitignore` đã tự bỏ qua toàn bộ nội dung trong `postinstall/*` và chỉ giữ các file `README.md`.
