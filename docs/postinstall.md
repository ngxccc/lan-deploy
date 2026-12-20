# Windows Post-Install (`custom/postinstall/`)

Thư mục `<runtime-dir>/custom/postinstall/` chứa tài nguyên để máy trạm **tự động cài đầy đủ driver (màn hình/GPU, âm thanh, chipset, mạng LAN/Wi-Fi)**, chạy công cụ **SDIO** và cài **phần mềm/script** ngay lần đầu khởi động vào Windows sau khi bung ảnh.

## Cấu trúc thư mục

- `custom/postinstall/drivers/`: Gói driver Windows (`.zip` hoặc thư mục chứa `.inf`/`.sys`/`.cat`).
- `custom/postinstall/tools/`: Công cụ cài driver BYOB (khuyến nghị **Snappy Driver Installer Origin / SDIO**).
- `custom/postinstall/scripts/`: Bộ cài `.msi` và script chạy tuần tự trên Windows (`.ps1`, `.cmd`, `.bat`).
- `custom/postinstall/office365/`: Bộ đệm cài offline Microsoft 365 ODT (tự tạo khi dùng tính năng Office 365).

## Luồng hoạt động

1. Trong pha Linux PXE, Agent tải binary Windows `lan-deploy-agent.exe` từ máy chủ (`/api/runner/windows/meta` & `/runner/windows/lan-deploy-agent.exe`), xác thực header PE + SHA-256 rồi ghi `lan-deploy-agent.exe` và `manifest.json` (kèm gói driver mạng offline `.zip` nếu chọn) vào `C:\ProgramData\LanDeploy\`, sau đó gắn hook chạy trực tiếp `"C:\ProgramData\LanDeploy\lan-deploy-agent.exe" postinstall -base-dir "C:\ProgramData\LanDeploy"`:
   - **`runonce`** *(mặc định)*: ghi khóa `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce\LanDeployPostInstall` bằng `hivexregedit`.
   - **`setupcomplete`**: cài `C:\Windows\Setup\Scripts\SetupComplete.cmd` (bảo toàn script OEM cũ nếu có qua `cmd /c`).
2. Máy trạm chuyển sang **`post_install` (99%)**, giải phóng ngay slot PXE cho máy tiếp theo rồi khởi động vào Windows.
3. Khi vào Windows, `lan-deploy-agent.exe postinstall` (native Go, kiểm tra quyền Administrator) chạy lần lượt:
   - Cài driver mạng offline (`pnputil.exe`), sau đó chờ kết nối LAN tới máy chủ (`/api/snapshot`).
   - Tải và cài gói **Driver Pack** qua HTTP (`pnputil.exe /add-driver *.inf /subdirs /install`, hỗ trợ `.zip` giải nén an toàn chống Zip-Slip hoặc thư mục).
   - Tải và chạy **SDIO** (`SDIO_x64*.exe` ưu tiên, sau đó `SDIO*.exe`, tham số `-autoinstall -autoclose -nologfile -license`) nếu có chọn.
   - Tải và chạy tuần tự các **Scripts / MSI** (`.msi`, `.ps1`, `.cmd`, `.bat`).
   - Xóa gói tạm (giữ `C:\ProgramData\LanDeploy\postinstall.log` và `lan-deploy-agent.exe`), tải log lên máy chủ và báo **`completed` (100%)** về Web UI.

## Chi tiết từng thư mục con

### 1. Driver Packs (`custom/postinstall/drivers/`)

- **Driver mạng offline (`NICDriverPack`, bắt buộc `.zip`):** dùng cho dòng máy chưa có sẵn driver LAN trong ảnh Windows. Agent giải nén vào `C:\ProgramData\LanDeploy\nic-drivers\` ngay trong pha Linux PXE.
- **Gói driver đầy đủ (`DriverPack`, thư mục hoặc `.zip`):** export nhanh từ máy mẫu bằng PowerShell (Admin):
  ```powershell
  Export-WindowsDriver -Online -Destination D:\ExportedDrivers
  ```
- Quy tắc đặt tên: chỉ dùng chữ không dấu, số, `.`, `-`, `_`, khoảng trắng, `(` `)`; tránh `&`, `|`, `;`, `%`, `$`, `!`, `/`, `\`.

### 2. BYOB Driver Tools (`custom/postinstall/tools/`)

- Đặt thư mục SDIO (ví dụ `custom/postinstall/tools/SDIO/` chứa `SDIO_x64_R*.exe`, `indexes/`, `drivers/`) hoặc nén thành `custom/postinstall/tools/SDIO.zip`.
- Chọn gói trên Web UI mục **Cấu hình bung ảnh → Công cụ driver BYOB**.

### 3. Installers & Scripts (`custom/postinstall/scripts/`)

- **Built-in Tasks** (không cần viết script, tick trực tiếp trên Web UI): tắt Sleep/Hibernate, tắt Fast Startup, múi giờ UTC+7 + NTP, bật RDP + mở port 3389, dọn `%TEMP%`.
- **File `.msi` (Zero-Script Silent Install):** chép trực tiếp vào `custom/postinstall/scripts/`, runner tự chạy `msiexec.exe /i "<file.msi>" /qn /norestart`.
- **Script tùy chỉnh (`.ps1`, `.cmd`, `.bat`):** đặt tiền tố số (`01-7zip.msi`, `02-custom.ps1`) để kiểm soát thứ tự chạy.
