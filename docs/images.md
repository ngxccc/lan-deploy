# Thư mục ảnh hệ điều hành (`images/`)

Đặt toàn bộ file ảnh hệ điều hành cần triển khai qua mạng LAN vào `<runtime-dir>/images/`. `lan-deploy` tự động quét và hiển thị danh sách ảnh trên giao diện Web UI Dashboard (`http://<server-ip>:8080`).

## Các định dạng ảnh được hỗ trợ

| Định dạng | Công cụ bung trên Client | Ghi chú khuyến nghị |
| :--- | :--- | :--- |
| **`.tbi`** | TeraByte `imagel` (`custom/plugins/imagel`) | **Khuyến nghị chính.** Ví dụ `NVT.TBI` (ảnh 1 phân vùng ổ `C:` 100 GB chuẩn MBR). Bung được cho **cả máy Legacy/MBR và UEFI/GPT** mà không cần tạo 2 bản ảnh hay chuyển đổi GPT↔MBR. |
| **`.wim` / `.esd`** | `wimlib-imagex` (có sẵn trong `initramfs`) | Chuẩn ảnh file-based của Microsoft Windows (Windows 10/11). Linh hoạt kích thước ổ đích. |
| **`.img.zst` / `.partclone`** | `zstd` + `partclone` / `dd` (có sẵn trong `initramfs`) | Ảnh raw hoặc partclone nén bằng Zstandard tốc độ giải nén cao. |

## Quy ước đặt tên & dung lượng khuyến nghị

- **Đặt tên không dấu, không khoảng trắng** để tránh lỗi đường dẫn hoặc dòng lệnh, ví dụ:
  - `NVT.TBI`
  - `Win10_Pro_LabA_C100G.tbi`
  - `Win11_24H2_Office.wim`
  - `Ubuntu24_Lab.img.zst`
- Với SSD 120 GB (thực tế ~111.79 GiB khả dụng), nên giữ phân vùng nguồn ở mức ≤ 100 GB (hoặc bật chế độ scale/fit của `imagel`) để chừa chỗ cho phân vùng EFI (ESP ~100-260 MB) và MSR (16 MB) khi bung sang máy UEFI/GPT.
- Kiểm tra toàn vẹn file `.tbi` trước khi triển khai hàng loạt (ví dụ `sha256sum images/NVT.TBI` hoặc lệnh verify của TeraByte) để tránh lỗi `2233` do file ảnh lỗi.
