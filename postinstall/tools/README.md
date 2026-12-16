# BYOB Driver Tools (`postinstall/tools/`)

Đặt công cụ cài driver tự động (khuyến nghị **Snappy Driver Installer Origin / SDIO**) vào thư mục này ở dạng **thư mục** hoặc **file `.zip`**.

## Hướng dẫn dùng Snappy Driver Installer Origin (SDIO)

1. Tải **SDIO** chính chủ và tải sẵn các gói driverpack (`drivers\DP_Video_*.7z`, `DP_Sound_*.7z`, `DP_Chipset_*.7z`, `DP_LAN_*.7z`, `DP_WLAN_*.7z`...) cho dàn máy phòng thực hành.
2. Chép cả thư mục SDIO (chứa `SDIO_x64_R*.exe`, `SDIO_R*.exe`, `indexes/`, `drivers/`) vào:
   ```text
   postinstall/tools/SDIO/
   ```
   *(hoặc nén thành `postinstall/tools/SDIO.zip`).*
3. Trên Web UI, vào mục **Cấu hình bung ảnh** và chọn gói trong ô **Công cụ driver BYOB**.
4. Khi vào Windows, runner tự tải gói, tìm `SDIO_x64*.exe` (hoặc `SDIO*.exe`) và chạy tự động:
   ```text
   SDIO_x64_Rxxx.exe -autoinstall -autoclose -nologfile -license
   ```
