# Windows Post-Install Scripts (`postinstall/scripts/`)

Đặt các script tùy chỉnh chạy tuần tự trên Windows (quyền Administrator) vào thư mục này.

## Định dạng hỗ trợ

- `.ps1` (PowerShell 5.1+, chạy với `-NoProfile -NonInteractive -ExecutionPolicy Bypass`)
- `.cmd` / `.bat` (chạy qua `cmd.exe /d /c call`)

## Gợi ý đặt tên theo thứ tự

Đặt tiền tố số để kiểm soát thứ tự chạy trên Web UI:

- `01-install-office-tools.ps1`: Cài phần mềm phòng máy (Unikey, 7-Zip, Chrome, VS Code...) bằng bộ cài silent nội bộ.
- `02-lab-tweaks.cmd`: Tinh chỉnh chính sách nguồn, tắt Sleep, cấu hình proxy/DNS nội bộ.

> **Lưu ý về SMB share tùy chỉnh:** `lan-deploy` không lưu mật khẩu SMB. Nếu cần mount ổ mạng có xác thực để cài bộ cài lớn (ví dụ Office, Adobe), hãy thực hiện trong script nội bộ của riêng bạn và không commit script chứa thông tin đăng nhập lên Git.
