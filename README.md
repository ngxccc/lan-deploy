# `lan-deploy` — Hệ thống triển khai ảnh Windows qua mạng LAN (PXE)

`lan-deploy` là bộ công cụ triển khai hệ điều hành qua mạng LAN viết hoàn toàn bằng **Go 1.19 (zero external dependencies)**, thiết kế thực chiến cho phòng máy doanh nghiệp/trường học (đặc biệt tối ưu cho dàn máy cũ **HP Compaq 6000 Pro** chạy Legacy BIOS kết hợp các dòng máy đời mới chạy **UEFI Secure Boot**).

---

## 1. Tổng quan & Tính năng chính

- **ProxyDHCP (mặc định) & Standalone DHCP linh hoạt:**
  - Chế độ **`proxy`** (mặc định): Chạy song song an toàn với Router/DHCP server hiện có của phòng máy — chỉ cung cấp thông tin PXE boot, **không cấp trùng IP**, không gây sập mạng nội bộ.
  - Chế độ **`standalone`**: Tự động cấp phát IP + PXE boot cho các switch cách ly hoàn toàn không có router.
- **Hỗ trợ đồng thời 2 chuẩn Boot: Legacy BIOS (MBR) & UEFI Secure Boot (GPT):**
  - **Legacy BIOS:** Dùng `undionly.kpxe` (iPXE) để tải nhân Linux qua HTTP tốc độ cao.
  - **UEFI Secure Boot:** Dùng chuỗi ký số chuẩn Microsoft/Debian (`shimx64.efi` → `grubx64.efi` → signed `vmlinuz`) — **không cần tắt Secure Boot** trên máy đời mới.
- **Một file `.tbi` duy nhất bung cho cả Legacy/MBR & UEFI/GPT (Universal Image Deploy):**
  - Chỉ cần duy trì **1 file ảnh duy nhất** của phân vùng ổ `C:` 100 GB chuẩn MBR (ví dụ `NVT.TBI`).
  - Không cần chuyển đổi MBR ↔ GPT thủ công hay lưu 2 bộ ảnh riêng biệt. Khi bung sang máy UEFI/GPT, Agent tự khởi tạo bảng phân vùng GPT (ESP FAT32 + MSR + phân vùng `C:` NTFS), bung dữ liệu `.tbi` bằng **TeraByte Image for Linux (`imagel`)**, tự động cài bootloader EFI và vá (patch) hive Windows BCD chuẩn Microsoft từ `bcd_uefi.template`. Tương tự với máy Legacy/MBR bằng `bcd_legacy.template`.
  - Hỗ trợ thêm định dạng `.wim` / `.esd` (`wimlib`) và `.img.zst` / `.img` (`partclone` + `zstd`, hỗ trợ stream trực tiếp qua HTTP không cần tải tệp đệm).
- **Tăng tốc bung hàng loạt (SMB Auto-Detect + Multicast Native Go tích hợp sẵn):**
  - Tự dò SMB share đang chia sẻ thư mục `images/` trên Windows/Linux, cho phép **Tự động điền** URL SMB và hỗ trợ đăng nhập `Username`/`Password` (ẩn mật khẩu trên API/SSE).
  - Tích hợp **Multicast Native Go (`internal/mcast`)**: chạy ngay trên cả Windows và Linux không cần cài `udpcast`/`udp-sender`, gộp nhiều máy trạm cùng bung 1 đợt sóng duy nhất với truyền lại theo NACK bitmap, giới hạn băng thông và kiểm tra toàn vẹn SHA-256 (stream trực tiếp không đệm cho Partclone, nhận 1 đợt rồi bung cục bộ cho `.tbi`/`.wim`/`.esd`).
- **Smart Concurrency Queue (Hàng đợi thông minh):**
  - Giới hạn số máy bung song song để tối ưu băng thông Gigabit Switch và tránh nghẽn I/O ổ cứng máy chủ; các máy vượt ngưỡng tự động xếp hàng và vào bung ngay khi có slot trống.
- **Approve-to-Deploy Safety Gate (Cổng duyệt an toàn):**
  - Máy trạm sau khi PXE boot lên luôn ở trạng thái **chờ duyệt (Pending)**. Không có ổ cứng nào bị xóa hay ghi đè cho đến khi kỹ thuật viên chọn ảnh và nhấn **Duyệt bung (Approve)** trên Web UI Dashboard.
- **Đồng bộ RTC & Đặt tên máy tự động:**
  - Tự động đồng bộ thời gian từ Server xuống đồng hồ phần cứng (RTC) của máy trạm (hữu ích khi dàn máy cũ cạn pin CMOS) và tự động thiết lập tên máy (`ComputerName`) trong Windows sau khi bung xong.
- **Tự động cài đầy đủ Driver & Phần mềm khi vào Windows (Windows Post-Install):**
  - Khi khởi động lần đầu vào Windows, máy con tự chạy thẳng binary native Go `C:\ProgramData\LanDeploy\lan-deploy.exe postinstall` (qua `RunOnce` hoặc `SetupComplete.cmd`, không còn wrapper `.ps1`/`.cmd`) để cài đủ driver màn hình/GPU, âm thanh, chipset, LAN/Wi-Fi (`pnputil.exe`), chạy công cụ **BYOB SDIO** và các script `.ps1`/`.cmd`/`.bat` theo thứ tự.
  - Hỗ trợ chép sẵn gói driver mạng offline (`.zip`) vào `C:` trong pha Linux PXE, ánh xạ tự động **Model máy (DMI) → gói driver** theo từng dòng máy trong phòng thực hành, tự tải `postinstall.log` về máy chủ để xem trực tiếp trên Web UI, tự nhả slot hàng đợi (`post_install`) cho máy kế tiếp bung ngay và báo tiến độ thời gian thực.
- **Lưu cấu hình tự động (`config.json`):**
  - Mọi thiết lập trên Web UI được lưu nguyên tử vào `config.json` (có thể đổi đường dẫn qua `-config`) và tự khôi phục khi khởi động lại server; chế độ ProxyDHCP luôn ép `auto_approve=false` cả khi nạp lẫn khi lưu.
- **Menu WinPE cứu hộ tùy chọn:**
  - Chỉ cần thả file `.iso` (NHV Boot / Anhdv Boot) vào `bootassets/winpe/` để mở mục boot cứu hộ thủ công ngay từ menu PXE.
- **Đóng gói gọn nhẹ, không phụ thuộc bên ngoài:**
  - Go 1.19 thuần thư viện chuẩn (`zero external dependencies`), biên dịch ra đúng 2 file thực thi tĩnh thống nhất cho Windows (`lan-deploy.exe`) và Linux (`lan-deploy`) với các subcommand `server`, `agent`, `postinstall`, `bcdgen`, `doctor`, `version`.

---

## 2. Cấu trúc dự án

```text
lan-deploy/
├── cmd/
│   └── lan-deploy/                 # CLI thống nhất (server, agent, postinstall, bcdgen, doctor, version)
├── internal/                       # Các gói lõi (app, cli, contract, hostops, bcdgen, postinstall, pxe, server, agent, deploy, protocol)
├── dist/                           # 2 binary sau khi build (lan-deploy.exe, lan-deploy)
├── plugins/
│   └── terabyte/
│       ├── README.md               # Hướng dẫn đặt binary TeraByte bản quyền
│       └── imagel                  # [Bạn tự chép vào] TeraByte Image for Linux 64-bit
├── images/
│   ├── README.md                   # Hướng dẫn chuẩn bị file ảnh OS
│   └── NVT.TBI                     # [Bạn tự chép vào] File .tbi / .wim / .esd / .img.zst
├── postinstall/                    # (Tùy chọn) Driver, SDIO và script tự chạy khi vào Windows
│   ├── README.md                   # Hướng dẫn tổng quan Windows Post-Install
│   ├── drivers/                    # Gói driver (.zip hoặc thư mục chứa .inf/.sys)
│   ├── tools/                      # Công cụ BYOB (ví dụ: Snappy Driver Installer Origin / SDIO)
│   └── scripts/                    # Script chạy tuần tự (.ps1, .cmd, .bat)
├── bootassets/
│   ├── README.md                   # Mô tả toàn bộ tài nguyên PXE boot
│   ├── undionly.kpxe               # iPXE cho máy Legacy BIOS
│   ├── shimx64.efi                 # Shim đã ký Microsoft UEFI CA (Secure Boot)
│   ├── grubx64.efi                 # Signed GRUB netboot (grubnetx64.efi.signed)
│   ├── vmlinuz                     # Nhân Linux x86_64 đã ký Secure Boot
│   ├── initramfs.cpio.gz           # Alpine Linux tối giản + lan-deploy (~80–120 MB)
│   ├── bcd/
│   │   ├── bcd_uefi.template       # Mẫu Windows BCD cho UEFI/GPT (tạo 1 lần trên Windows)
│   │   └── bcd_legacy.template     # Mẫu Windows BCD cho Legacy/MBR (tạo 1 lần trên Windows)
│   └── winpe/                      # (Tùy chọn) File .iso WinPE cứu hộ (NHV Boot / Anhdv Boot)
├── scripts/
│   ├── build-all.sh                # Biên dịch 2 binary thống nhất (dist/lan-deploy.exe & dist/lan-deploy)
│   ├── fetch-bootassets.sh         # Tải/trích xuất undionly.kpxe, shimx64.efi, grubx64.efi, vmlinuz
│   ├── build-initramfs.sh          # Đóng gói Alpine initramfs chứa lan-deploy
│   └── vm-testbed/                 # Bộ script & hướng dẫn test trên QEMU, VirtualBox, VMware
├── Makefile
├── go.mod
└── README.md
```

---

## 3. Hướng dẫn Build & Chuẩn bị tài nguyên

### Yêu cầu chuẩn bị

- **Go 1.19 trở lên** (để build binary từ mã nguồn).
- **Linux (Debian/Ubuntu) hoặc WSL2 Ubuntu** (có `apt-get`, `docker` hoặc quyền `sudo`) để chạy `fetch-bootassets.sh` và `build-initramfs.sh`.
- **Windows 10/11 (quyền Administrator)** — chỉ dùng **1 lần duy nhất** để chạy `go run ./cmd/lan-deploy bcdgen` sinh 2 file mẫu BCD hợp lệ.

### Bước 1: Build toàn bộ binary Server & Agent

```bash
./scripts/build-all.sh
# Hoặc dùng Makefile:
make build
```

Kết quả nằm trong thư mục `dist/`:
- `dist/lan-deploy.exe` — Binary thống nhất cho Windows 64-bit (`server`, `bcdgen`, `doctor`, `version`; bấm đúp chạy mặc định `server`).
- `dist/lan-deploy` — Binary tĩnh cho Linux 64-bit (`CGO_ENABLED=0`, dùng cho cả Control Server và nhúng vào `initramfs.cpio.gz` chạy `lan-deploy agent`).

### Bước 2: Chép plugin TeraByte `imagel` và file ảnh OS

1. Chép file thực thi **TeraByte Image for Linux 64-bit (`imagel`)** có bản quyền của công ty vào:
   ```text
   plugins/terabyte/imagel
   ```
   *(Xem chi tiết tại `plugins/terabyte/README.md`.)*
2. Chép file ảnh hệ điều hành (`.tbi`, `.wim`, `.esd`, hoặc `.img.zst`) vào thư mục `images/`, ví dụ:
   ```text
   images/NVT.TBI
   ```
3. *(Tùy chọn)* Nếu cần menu cứu hộ WinPE, chép file `.iso` (NHV Boot / Anhdv Boot) vào `bootassets/winpe/`.

### Bước 3: Tạo 2 mẫu Windows BCD (chỉ chạy 1 lần trên Windows Admin)

Mở **PowerShell với quyền Run as Administrator** tại thư mục gốc dự án và chạy:

```powershell
go run ./cmd/lan-deploy bcdgen
```

Script tạo 2 đĩa ảo VHD tạm 64 MB với các định danh cố định, dùng `bcdedit.exe` chính chủ của Microsoft để sinh ra 2 file trong `bootassets/bcd/`, tự kiểm tra nhị phân rồi xóa sạch đĩa tạm:

| File đầu ra | Placeholder trong `internal/deploy/bcd.go` | Giá trị cố định |
| :--- | :--- | :--- |
| `bootassets/bcd/bcd_uefi.template` | GPT Disk GUID | `11111111-2222-3333-4444-555555555555` |
| `bootassets/bcd/bcd_uefi.template` | GPT Partition GUID | `66666666-7777-8888-9999-aaaaaaaaaaaa` |
| `bootassets/bcd/bcd_legacy.template` | MBR Disk Signature | `0xDEADBEEF` |
| `bootassets/bcd/bcd_legacy.template` | Partition Start Byte Offset | `0x0000000000100000` (1 MiB = `1048576` bytes) |

### Bước 4: Tải bộ PXE Bootloaders & Kernel (`fetch-bootassets.sh`)

Chạy trên Debian/Ubuntu (hoặc WSL2 Ubuntu):

```bash
./scripts/fetch-bootassets.sh
```

Script sẽ trích xuất tự động vào `bootassets/`:
- `undionly.kpxe` (từ gói `ipxe`)
- `shimx64.efi` (từ gói `shim-signed`)
- `grubx64.efi` (từ `grubnetx64.efi.signed` của gói `grub-efi-amd64-signed`)
- `vmlinuz` (nhân Linux đã ký Secure Boot)

### Bước 5: Đóng gói `bootassets/initramfs.cpio.gz` (`build-initramfs.sh`)

Chạy trên Linux/WSL2 (tự ưu tiên dùng Docker không cần root; nếu không có Docker thì chạy với `sudo` dùng chroot):

```bash
./scripts/build-initramfs.sh

# Nếu triển khai trên phần cứng thật (NIC Intel/Realtek, NVMe...), khuyến nghị nhúng kèm modules khớp với bootassets/vmlinuz:
./scripts/build-initramfs.sh --modules-dir /lib/modules/$(uname -r)
```

Script tạo ra `bootassets/initramfs.cpio.gz` (~80–120 MB) dựa trên Alpine Linux gồm đầy đủ `sfdisk`, `sgdisk`, `dosfstools`, `ntfs-3g`, `efibootmgr`, `cifs-utils`, `hivex`, `hivex-perl` (`hivexregedit`), `curl`, `partclone`, `wimlib`, `zstd`, `/usr/local/bin/lan-deploy` (đã tích hợp sẵn Native Go Multicast) và `/init` tự động cấu hình mạng DHCP, đọc tham số `server=http://<ip>:<port>` từ `/proc/cmdline` và khởi chạy Agent.

---

## 4. Hướng dẫn chạy & Sử dụng Web UI Dashboard

### Tham số dòng lệnh của Server (`lan-deploy server`)

| Cờ (Flag) | Mặc định | Mô tả |
| :--- | :--- | :--- |
| `-mode` | `proxy` | Chế độ DHCP: `proxy` (ProxyDHCP chạy chung router phòng máy) hoặc `standalone` (tự cấp IP trên switch riêng). |
| `-ip` | *(tự nhận)* | Địa chỉ IPv4 của card mạng LAN máy chủ. Nên chỉ định rõ nếu máy chủ có nhiều card mạng (Wi-Fi + LAN + VMware). |
| `-iface` | *(tự nhận)* | Tên giao diện mạng cụ thể (ví dụ `eth0`, `Ethernet`). |
| `-http-port` | `8080` | Cổng HTTP phục vụ Web UI Dashboard và truyền tải ảnh OS / `imagel` / `initramfs`. |
| `-dir` | `.` | Thư mục gốc chứa `bootassets/`, `images/`, `plugins/`, `postinstall/`. |
| `-config` | `<dir>/config.json` | Đường dẫn file JSON lưu cấu hình triển khai (ghi nguyên tử khi bấm Lưu trên Web UI). |
| `-pool-start` | *(trống)* | IP đầu dải cấp phát (bắt buộc khi dùng `-mode standalone`). |
| `-pool-end` | *(trống)* | IP cuối dải cấp phát (bắt buộc khi dùng `-mode standalone`). |
| `-mask` | `255.255.255.0` | Subnet mask cho chế độ `-mode standalone`. |
| `-no-pxe` | `false` | Chỉ bật HTTP/Web UI (không mở cổng DHCP 67 / TFTP 69) để test giao diện và dry-run không cần quyền root/Admin. |
| `-no-firewall` | `false` | Bỏ qua bước tự động thêm rule Windows Firewall khi chạy trên Windows. |
| `-ui` | `auto` | Chế độ giao diện Desktop: `auto` (bấm đúp `lan-deploy.exe` trên Windows tự mở cửa sổ App `--app` + System Tray & ẩn console), `app` (luôn mở cửa sổ App + System Tray), `browser` (mở trình duyệt mặc định), `none` (chỉ chạy CLI/headless). |

### Tham số dòng lệnh của Client Agent (`lan-deploy agent`)

| Cờ (Flag) | Mô tả |
| :--- | :--- |
| `-server` | Địa chỉ máy chủ (ví dụ `http://192.168.1.10:8080`). Trong môi trường PXE thật, `/init` tự đọc tham số `server=...` từ kernel cmdline. |
| `-dry-run` | Chế độ mô phỏng an toàn từ đầu đến cuối — **không ghi lên ổ cứng**. |
| `-mock-firmware` | Giả lập chuẩn firmware khi test dry-run: `legacy` hoặc `uefi`. |
| `-mock-mac` | Giả lập địa chỉ MAC riêng khi chạy nhiều agent dry-run song song trên cùng 1 máy. |
| `-work-dir` | Thư mục làm việc tạm cho plugin, điểm mount và bộ đệm ảnh (mặc định `/tmp/lan-deploy`). |

### Ví dụ khởi chạy thực tế

**1. Chạy trên máy chủ Windows trong mạng phòng máy đã có Router DHCP (ProxyDHCP — khuyến nghị):**
Mở PowerShell/CMD với quyền **Run as Administrator**:
```powershell
.\dist\lan-deploy.exe -mode proxy -ip 192.168.1.10 -http-port 8080 -dir .
```

**2. Chạy trên máy chủ Linux trong mạng switch cách ly không có Router (Standalone DHCP):**
```bash
sudo ./dist/lan-deploy server -mode standalone -ip 192.168.50.1 \
  -pool-start 192.168.50.50 -pool-end 192.168.50.200 -mask 255.255.255.0 -http-port 8080 -dir .
```

**3. Chạy thử giao diện & dry-run không cần quyền Admin/root:**
```bash
./dist/lan-deploy server -no-pxe -http-port 8080 -dir .
```

### Sử dụng Web UI Dashboard

1. Mở trình duyệt truy cập **`http://<server-ip>:8080`** (ví dụ `http://192.168.1.10:8080`).
2. Khi các máy trạm boot qua PXE thành công, chúng tự động xuất hiện trong bảng danh sách cùng **MAC, IP, chuẩn BIOS/UEFI, dung lượng ổ cứng phát hiện được** ở trạng thái **Chờ duyệt**.
3. Chọn file ảnh cần bung (ví dụ `NVT.TBI`), nhập hoặc xác nhận **tên máy (Hostname)**, cấu hình số luồng bung tối đa (Concurrency) nếu cần.
4. Nhấn **Approve / Duyệt bung** cho từng máy hoặc hàng loạt:
   - Các máy trong hạn mức luồng sẽ bắt đầu bung ngay; các máy còn lại tự động vào hàng đợi **Smart Concurrency Queue**.
   - Thanh tiến độ, tốc độ truyền (MB/s), trạng thái phân vùng & vá BCD được cập nhật thời gian thực trên trình duyệt.

---

### Tự động cài đầy đủ Driver & Phần mềm sau khi vào Windows (Post-Install)

1. Đặt gói driver vào `postinstall/drivers/`, công cụ SDIO vào `postinstall/tools/`, và script `.ps1`/`.cmd`/`.bat` vào `postinstall/scripts/` (xem chi tiết từng định dạng tại `postinstall/README.md`).
2. Trên Web UI Dashboard, vào mục **Cấu hình bung ảnh**, bật **Tự động cài driver & phần mềm khi vào Windows (Post-Install)**, chọn cơ chế `RunOnce` (khuyến nghị) hoặc `SetupComplete.cmd` (cho ảnh Sysprep), chọn gói cần chạy, đặt **Sau khi bung xong = Khởi động lại (Reboot)** rồi lưu cấu hình.
3. Nếu phòng máy có nhiều dòng phần cứng khác nhau, có thể khai báo thêm mục **Ánh xạ model máy (DMI) → gói driver** (ưu tiên khớp chính xác model, sau đó khớp chuỗi con dài nhất, không khớp thì dùng gói mặc định).
4. Sau khi bung xong `C:`, Agent ghi runner vào `C:\ProgramData\LanDeploy`, gắn hook và chuyển máy sang trạng thái **Cài driver (Windows)** (`99%`) để nhả slot PXE ngay. Khi vào Windows, máy tự tải gói qua HTTP, cài driver/script, gửi phần cuối `postinstall.log` (tối đa 64 KB) về máy chủ để xem qua nút **Xem log** trên Web UI, dọn file tạm (giữ `postinstall.log`) và báo **Hoàn tất (100%)**.

---

## 5. Hướng dẫn test trên máy ảo trước khi mang ra phòng máy thật

Luôn kiểm thử trước trên máy ảo theo đúng trình tự 3 bước để tránh rủi ro cho dữ liệu thật:

1. **Test Dry-Run ngay trên máy chủ (0% rủi ro):** Chạy `make run-dev`, rồi mở 2 terminal chạy `make dry-run-agent-legacy` và `make dry-run-agent-uefi` để kiểm tra Web UI, hàng đợi và logic chọn BCD template.
2. **Test Full PXE trong VirtualBox cách ly (`lan-deploy-lab`):** Chạy `./scripts/vm-testbed/setup-virtualbox-lab.sh` để tạo sẵn 2 máy ảo `LanDeploy-Client-Legacy-HP6000` (BIOS + 120 GB VDI) và `LanDeploy-Client-UEFI` (UEFI + 120 GB VDI), rồi test bung thật file `.tbi` của công ty.
3. **Hoặc test nhanh bằng QEMU/VMware Workstation:** Dùng `./scripts/vm-testbed/test-qemu-pxe.sh` (hỗ trợ cả Direct Boot lẫn Bridge Full PXE).

> Xem hướng dẫn chi tiết từng lệnh và checklist nghiệm thu tại **`scripts/vm-testbed/README.md`**.

---

## 6. Quy trình triển khai thực tế: HP Compaq 6000 Pro (Legacy F12) & Máy mới (UEFI Secure Boot)

### Chuẩn bị hạ tầng phòng máy

- Dùng **Switch 1 Gbps**; máy chủ triển khai nên cắm dây **CAT5e/CAT6 chuẩn Gigabit** trực tiếp vào switch trung tâm và chứa thư mục `images/` trên **SSD** (đọc tuần tự cao).
- Khởi chạy `lan-deploy` ở chế độ `-mode proxy` (nếu cắm chung mạng phòng máy có router) hoặc `-mode standalone` (nếu rút dây uplink và chỉ cắm cục bộ vào switch).
- Thiết lập giới hạn luồng bung đồng thời (Smart Concurrency) khoảng **3–5 máy/lượt** trên switch 1 Gbps (mỗi máy đạt ~20–35 MB/s ổn định, tổng băng thông bão hòa ~110 MB/s).

### A. Trên dàn HP Compaq 6000 Pro (Legacy BIOS)

1. **Thiết lập BIOS (nhấn `F10` lúc khởi động — chỉ cần kiểm tra 1 lần nếu máy chưa bật PXE):**
   - `Storage` → `Storage Options` → `SATA Emulation`: chọn **AHCI** (tránh để IDE nếu ảnh Windows 10/11 cài ở chế độ AHCI).
   - `Advanced` → `Power-On Options` / `Device Options`: đảm bảo **Network PXE Option ROM Download** = **Enable**.
   - Lưu lại (`File` → `Save Changes and Exit`).
2. **Khởi động vào PXE:**
   - Bật nguồn, nhấn liên tục **`F12` (Network Service Boot)** khi thấy logo HP.
   - Nếu máy báo lỗi `162` hoặc `163` do hết pin CMOS, nhấn **`F1`** để tiếp tục boot rồi bấm nhanh `F12` (xem mục 7 bên dưới).
   - Máy nhận `undionly.kpxe` → tải `vmlinuz` + `initramfs.cpio.gz` → báo danh lên Web UI với nhãn **Legacy/MBR**.

### B. Trên dàn máy đời mới (UEFI Secure Boot)

1. **Thiết lập UEFI BIOS (không cần tắt Secure Boot):**
   - Bật **UEFI Network Stack** / **IPv4 PXE Support** = **Enabled**.
   - Giữ nguyên **Secure Boot = Enabled** (`lan-deploy` dùng `shimx64.efi` + `grubx64.efi` + `vmlinuz` đã ký hợp lệ).
2. **Khởi động vào PXE:**
   - Nhấn phím Boot Menu (`F12` trên Dell/Lenovo/Acer, `F9` trên HP đời mới, `F8` trên ASUS) → chọn **UEFI: IPv4 PXE / Network Boot**.
   - Máy tự động tải `shimx64.efi` → `grubx64.efi` → nhân Linux → báo danh lên Web UI với nhãn **UEFI/GPT**.

### C. Duyệt & Hoàn tất theo lô

1. Quan sát trên Web UI Dashboard xác nhận đúng số lượng máy, đúng dung lượng ổ đích (tránh máy còn gắn nhầm USB/ổ cứng dữ liệu phụ).
2. Chọn ảnh `NVT.TBI`, đặt quy ước tên máy (ví dụ `LAB01-PC01`, `LAB01-PC02`, ...), nhấn **Approve**.
3. Đợi hàng đợi chạy xong 100%, máy trạm tự đồng bộ giờ RTC, vá BCD, đổi tên máy và khởi động lại vào Windows sẵn sàng sử dụng.

---

## 7. Xử lý sự cố thường gặp (Troubleshooting)

### 1. Windows Firewall chặn PXE / TFTP / HTTP
- **Triệu chứng:** Máy trạm dừng ở `PXE-E51` / `PXE-E32: TFTP open timeout`, hoặc boot xong `undionly.kpxe` nhưng không tải được HTTP từ cổng `8080`.
- **Cách xử lý:**
  - Chạy `lan-deploy.exe` bằng quyền **Run as Administrator** (không gắn cờ `-no-firewall`) để chương trình tự mở cổng.
  - Đảm bảo Profile mạng LAN trên Windows đang đặt là **Private** (không phải Public).
  - Nếu chạy với `-no-firewall` hoặc muốn mở thủ công qua PowerShell (Admin):
    ```powershell
    New-NetFirewallRule -DisplayName "lan-deploy DHCP/Proxy" -Direction Inbound -Protocol UDP -LocalPort 67,4011 -Action Allow
    New-NetFirewallRule -DisplayName "lan-deploy TFTP"       -Direction Inbound -Protocol UDP -LocalPort 69 -Action Allow
    New-NetFirewallRule -DisplayName "lan-deploy HTTP"       -Direction Inbound -Protocol TCP -LocalPort 8080 -Action Allow
    ```

### 2. Xung đột DHCP (`DHCP Conflict`)
- **Triệu chứng:** Máy trạm nhận sai IP, rớt mạng nội bộ hoặc báo `PXE-E53: No boot filename received`.
- **Cách xử lý:**
  - **Tuyệt đối không** chạy `-mode standalone` khi mạng đang cắm chung với Router/Windows DHCP Server của cơ quan — hãy dùng mặc định **`-mode proxy`**.
  - Kiểm tra trên router hoặc switch xem có bật DHCP Snooping / Option 66-67 cũ đang trỏ sang server PXE khác (như WDS/FOG/Serva) hay không; tắt Option 66/67 cũ nếu muốn `lan-deploy` quản lý PXE.
  - Khi chạy trên máy có nhiều card mạng (Wi-Fi, VMware VMnet, VirtualBox Host-Only), **luôn truyền rõ `-ip <IP_card_LAN>`** để Server bind đúng card mạng cắm ra switch.

### 3. Lỗi `162-System Options Not Set` / `163-Time & Date Not Set` trên HP Compaq 6000 Pro
- **Nguyên nhân:** Pin CMOS (CR2032) trên mainboard máy HP Compaq 6000 Pro đã cạn, làm mất cấu hình ngày giờ và thiết lập BIOS mỗi khi rút điện.
- **Cách xử lý:**
  - Thay pin **CR2032** mới (giá rất rẻ) và lưu lại cấu hình BIOS (`F10` → bật PXE + AHCI).
  - Nếu chưa kịp thay pin ngay lúc bung máy: nhấn **`F1`** để bỏ qua màn hình cảnh báo `162/163`, sau đó nhấn `F12` vào PXE. Sau khi Agent kết nối tới Server, `lan-deploy` sẽ **tự động đồng bộ ngày giờ chuẩn từ Server xuống đồng hồ RTC** giúp Windows sau khi bung không bị lỗi chứng chỉ SSL/HTTPS do sai năm!

### 4. Máy RAM thấp (2–4 GB trên HP Compaq 6000 Pro) khi bung ảnh `.tbi` lớn
- Khi chạy trong môi trường Linux initramfs (RAM disk `tmpfs`), nếu cấu hình **SMB Share (`//server-ip/images`)** trong Web UI (có nút **Tự động điền**, gợi ý lệnh tạo share Windows/Linux và tùy chọn `Username`/`Password`), Agent tự mount trực tiếp qua `cifs` ở chế độ đọc (**0 MB RAM đệm ảnh** và bỏ bước tải tệp tạm).
- Nếu dùng HTTP thuần và RAM trống không đủ chứa file `.tbi`, Agent tự động tạm đệm file ảnh lên phân vùng `D:` (chế độ `Split C:+D:`) rồi xóa sạch ngay sau khi bung xong `C:`.

### 5. Scale phân vùng khi bung ảnh 100 GB lên SSD 120 GB
- **Bản chất:** SSD dán nhãn **120 GB** thực tế hệ nhị phân chỉ có khoảng **111.79 GiB** (120 × 10⁹ bytes). Khi bung lên máy UEFI/GPT, ổ đĩa còn cần khoảng 100–260 MB cho phân vùng EFI (ESP) + 16 MB MSR + bảng GPT.
- **Khuyến nghị:**
  - Giữ phân vùng `C:` trong file ảnh nguồn `.tbi` ở mức **≤ 100 GB** (như `NVT.TBI` 100 GB) và dữ liệu thực tế bên trong nhỏ hơn dung lượng ổ đích; `lan-deploy agent` sẽ tự tạo phân vùng đích chiếm tối đa phần không gian còn lại trên SSD 120 GB và scale/mở rộng hệ thống tệp NTFS sạch sẽ mà không bị tràn dung lượng.
  - Nếu ổ đích có dung lượng nhỏ hơn phân vùng gốc (ví dụ SSD 120 GB bị trừ over-provisioning chỉ còn ~110 GB trong khi ảnh gốc tạo ở phân vùng > 110 GB), hãy đảm bảo chế độ tự co giãn phân vùng (auto-scale) của TeraByte `imagel` hoạt động và dung lượng dữ liệu đã dùng (`used space`) trong ảnh nhỏ hơn ổ đích tối thiểu 5 GB.

### 6. Lỗi TeraByte `2233` và `2206`
- **Lỗi `2233` (Read/Write error / Image corrupt / Insufficient destination size):**
  - **Nguyên nhân thường gặp:** File `.tbi` bị lỗi hoặc tải bị ngắt quãng giữa chừng do dây mạng lỏng/switch nghẽn; ổ SSD đích có bad sector hoặc cáp SATA lỏng; dung lượng phân vùng đích nhỏ hơn kích thước tối thiểu ảnh yêu cầu.
  - **Cách khắc phục:**
    1. Kiểm tra lại toàn vẹn file ảnh trên máy chủ (`sha256sum images/NVT.TBI` so với bản gốc hoặc chạy kiểm tra bằng TeraByte).
    2. Giảm số luồng bung đồng thời (Smart Concurrency) xuống 2–3 máy nếu thấy mạng chập chờn.
    3. Kiểm tra lại cáp SATA/SMART của ổ cứng máy trạm bị lỗi `2233`.
- **Lỗi `2206` (Cannot open image file / Target volume locked or inaccessible):**
  - **Nguyên nhân thường gặp:** Đường dẫn file ảnh sai tên/chứa ký tự lạ hoặc phân vùng đích vẫn đang bị mount/bận khi gọi `imagel`; hoặc phiên bản `imagel` trong `plugins/terabyte/imagel` sai kiến trúc (32-bit thay vì 64-bit) / thiếu quyền thực thi.
  - **Cách khắc phục:**
    1. Kiểm tra `file plugins/terabyte/imagel` phải là bản **64-bit x86-64** và có quyền thực thi (`chmod +x`).
    2. Đặt tên file trong `images/` ngắn gọn, không dấu, không khoảng trắng (ví dụ `NVT.TBI`).
    3. Kiểm tra log trên Web UI hoặc nhấn mở shell trên máy trạm để đảm bảo không có tiến trình nào đang mount phân vùng đích (`/dev/sda1`, `/dev/nvme0n1p3`) trước khi `imagel` chạy.
