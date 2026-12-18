# TeraByte Image for Linux Plugin (`plugins/terabyte/`)

Thư mục này dùng để chứa file thực thi **`imagel`** (TeraByte Image for Linux bản 64-bit) có bản quyền của công ty/đơn vị bạn.

> **Lưu ý bản quyền:** Repo `lan-deploy` **không** đính kèm nhị phân thương mại của TeraByte. Bạn cần tự chép file `imagel` hợp lệ từ bộ cài TeraByte Image for Linux của công ty vào đúng đường dẫn bên dưới.

## Đường dẫn yêu cầu

```text
plugins/terabyte/imagel
```

## Cách chuẩn bị file `imagel`

1. Giải nén gói **Image for Linux (IFL)** của TeraByte (chọn bản **64-bit / x86_64** tương thích với kernel Linux amd64 trong `bootassets/vmlinuz`).
2. Chép file thực thi `imagel` vào thư mục này:
   ```bash
   cp /path/to/ifl-x64/imagel plugins/terabyte/imagel
   chmod +x plugins/terabyte/imagel
   ```
3. Kiểm tra nhanh kiến trúc file (nên là `ELF 64-bit LSB executable, x86-64`):
   ```bash
   file plugins/terabyte/imagel
   ```

## Cơ chế hoạt động

- Khi `lan-deploy server` khởi chạy, máy chủ tự động kiểm tra sự tồn tại của `plugins/terabyte/imagel` và phục vụ file này qua HTTP nội bộ cho các máy trạm.
- Khi kỹ thuật viên duyệt bung file `.tbi` (ví dụ `NVT.TBI`), `lan-deploy agent` trên máy trạm sẽ tự tải `imagel` vào RAM (`/tmp/imagel`), cấp quyền thực thi và gọi `imagel` để bung phân vùng Windows trực tiếp lên phân vùng đích đã được chuẩn bị sẵn (hỗ trợ cả máy đích Legacy/MBR lẫn UEFI/GPT).
- Nếu thiếu `plugins/terabyte/imagel`, các ảnh `.wim` và `.img.zst` vẫn có thể hoạt động bình thường, nhưng tác vụ bung ảnh `.tbi` sẽ báo lỗi thiếu công cụ `imagel`.
