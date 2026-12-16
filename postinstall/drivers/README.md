# Windows Driver Packs (`postinstall/drivers/`)

Đặt các gói driver Windows (GPU/màn hình, âm thanh, chipset, LAN, Wi-Fi, NVMe...) vào thư mục này.

## Định dạng hỗ trợ

1. **Driver mạng offline (`NICDriverPack`, bắt buộc `.zip`):**
   - Dùng cho các dòng máy chưa có sẵn driver card mạng LAN trong file ảnh Windows.
   - Đặt file nén `.zip` (ví dụ `nic-lan-realtek-intel.zip`) chứa các file `.inf`/`.sys`/`.cat`.
   - Agent giải nén trực tiếp vào `C:\ProgramData\LanDeploy\nic-drivers\` ngay trong pha Linux PXE để Windows có mạng ngay khi vừa khởi động.
2. **Gói driver đầy đủ (`DriverPack`, thư mục hoặc `.zip`):**
   - Chứa driver đầy đủ theo từng hãng/dòng máy (ví dụ `HP-6000-Pro-AllDrivers.zip` hoặc thư mục `Dell-OptiPlex-Win10/`).
   - Bạn có thể export nhanh toàn bộ driver từ một máy mẫu đã cài đủ driver bằng lệnh PowerShell (Admin):
     ```powershell
     Export-WindowsDriver -Online -Destination D:\ExportedDrivers
     ```
   - Chép thư mục vừa export (hoặc nén thành `.zip`) vào `postinstall/drivers/`.

## Quy tắc đặt tên

- Chỉ dùng chữ cái không dấu, số, `.`, `-`, `_`, khoảng trắng, `(` `)`.
- Tránh ký tự đặc biệt (`&`, `|`, `;`, `%`, `$`, `!`, `/`, `\`).
