# TeraByte Image for Linux Plugin (`custom/plugins/imagel`)

Thư mục `custom/plugins/` trong thư mục chạy thực tế (`-dir`) chứa file thực thi **`imagel`** (TeraByte Image for Linux bản 64-bit) có bản quyền của công ty/đơn vị bạn.

> **Lưu ý bản quyền:** Repo `lan-deploy` **không** đính kèm nhị phân thương mại của TeraByte. Bạn cần tự chép file `imagel` hợp lệ từ bộ cài TeraByte Image for Linux của công ty hoặc tải qua Web UI (`Cài đặt / Ảnh hệ điều hành`).

## Đường dẫn yêu cầu

```text
<runtime-dir>/custom/plugins/imagel
```

## Cách chuẩn bị file `imagel`

1. Giải nén gói **Image for Linux (IFL)** của TeraByte (chọn bản **64-bit / x86_64** tương thích với kernel Linux amd64 trong `bootassets/vmlinuz`).
2. Chép file thực thi `imagel` vào đúng đường dẫn:
   ```bash
   mkdir -p custom/plugins
   cp /path/to/ifl-x64/imagel custom/plugins/imagel
   chmod +x custom/plugins/imagel
   ```
3. Kiểm tra nhanh kiến trúc file (nên là `ELF 64-bit LSB executable, x86-64`):
   ```bash
   file custom/plugins/imagel
   ```

## Cơ chế hoạt động

- Khi `lan-deploy server` khởi chạy, máy chủ tự động kiểm tra sự tồn tại của `custom/plugins/imagel` và phục vụ file này qua HTTP nội bộ (`/plugins/imagel`) cho các máy trạm.
- Khi kỹ thuật viên duyệt bung hoặc capture file `.tbi` (ví dụ `NVT.TBI`), `lan-deploy agent` trên máy trạm tự tải `imagel` vào RAM (`/tmp/imagel`), cấp quyền thực thi và gọi `imagel` trực tiếp (hỗ trợ cả máy đích Legacy/MBR lẫn UEFI/GPT).
- Nếu thiếu `custom/plugins/imagel`, các ảnh `.wim`, `.esd`, `.img.zst` và `.partclone` vẫn hoạt động bình thường, nhưng tác vụ `.tbi` sẽ báo lỗi thiếu công cụ `imagel`.
