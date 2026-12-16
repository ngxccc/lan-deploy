# Hướng dẫn test `lan-deploy` trên máy ảo trước khi triển khai thực tế

Tài liệu này hướng dẫn từng bước kiểm thử toàn bộ luồng PXE boot, phân vùng, bung ảnh `.tbi` (ví dụ `NVT.TBI`) và vá Windows BCD trên **chế độ Dry-Run**, **VirtualBox**, **VMware Workstation**, và **QEMU/KVM** — đảm bảo mọi thứ chạy mượt trên cả **Legacy BIOS (MBR)** lẫn **UEFI (GPT)** trước khi mang ra dàn máy thật **HP Compaq 6000 Pro**.

---

## Giai đoạn 1: Test Dry-Run không rủi ro ngay trên máy chủ (5 phút)

Bước này kiểm tra toàn bộ Server, Web UI Dashboard, **Approve-to-Deploy Safety Gate**, **Smart Concurrency Queue**, và logic Agent **mà không cần quyền root, không mở cổng DHCP 67, và không ghi lên bất kỳ ổ đĩa nào**.

### 1. Chạy Server ở chế độ HTTP/UI-only (`-no-pxe`)

Mở Terminal #1 tại thư mục gốc `lan-deploy`:

```bash
# Linux / macOS / WSL2
go run ./cmd/server -no-pxe -http-port 8080 -dir .

# Hoặc dùng binary đã build sẵn trên Windows:
.\dist\lan-deploy-server.exe -no-pxe -http-port 8080 -dir .
```

### 2. Chạy 2 Agent giả lập Legacy & UEFI ở chế độ `-dry-run`

Mở Terminal #2 (giả lập máy HP Compaq 6000 Pro chạy Legacy BIOS):

```bash
go run ./cmd/agent -server http://127.0.0.1:8080 -dry-run -mock-firmware legacy
```

Mở Terminal #3 (giả lập máy đời mới chạy UEFI):

```bash
go run ./cmd/agent -server http://127.0.0.1:8080 -dry-run -mock-firmware uefi
```

### 3. Kiểm tra trên Web UI Dashboard

1. Mở trình duyệt truy cập **`http://127.0.0.1:8080`**.
2. Kiểm tra cả 2 máy giả lập hiện lên đúng chuẩn firmware (`Legacy/MBR` và `UEFI/GPT`) ở trạng thái **Chờ duyệt (Pending Approval)**.
3. Chọn file ảnh `.tbi` trong danh sách `images/`, thiết lập tên máy và nhấn **Approve / Duyệt bung**.
4. Quan sát tiến độ chạy từ 0% → 100% và log chi tiết trên Terminal Agent (xác nhận logic chọn template `bcd_legacy.template` / `bcd_uefi.template` đúng, không ghi đè đĩa thật).

---

## Giai đoạn 2: Test Full PXE + Bung ảnh `.tbi` thật trên VirtualBox (Khuyến nghị)

Cách an toàn nhất để test mạng PXE thật trên Windows hoặc Linux là tạo một mạng **Internal Network (`lan-deploy-lab`)** hoàn toàn tách biệt với mạng văn phòng/trường học (không lo xung đột DHCP).

### 1. Tạo tự động 2 máy trạm ảo bằng script

Chạy script có sẵn (hỗ trợ Linux, macOS, Git Bash / WSL trên Windows có `VBoxManage` trong PATH):

```bash
./scripts/vm-testbed/setup-virtualbox-lab.sh
```

Script tự tạo 2 máy ảo gắn vào mạng nội bộ `lan-deploy-lab`, bật PXE boot ưu tiên hàng đầu (`net` → `disk`), mỗi máy có ổ cứng ảo **120 GB dynamic VDI** (chỉ chiếm dung lượng thật tương ứng dữ liệu ghi vào):

- **`LanDeploy-Client-Legacy-HP6000`**: Chuẩn Legacy BIOS (mô phỏng HP Compaq 6000 Pro).
- **`LanDeploy-Client-UEFI`**: Chuẩn UEFI/GPT (mô phỏng máy đời mới).

*(Các tùy chọn khác: `--recreate` để tạo mới sạch sẽ, `--start` để khởi động nhanh cả 2 máy, `--destroy` để dọn dẹp lab).*

### 2. Cấu hình máy chủ ảo (Server VM) trong mạng `lan-deploy-lab`

1. Dùng 1 VM Windows 10/11 hoặc Linux làm máy chủ triển khai.
2. Trong VirtualBox Settings → **Network**:
   - **Adapter 1**: `Internal Network`, Name = **`lan-deploy-lab`**, Promiscuous Mode = `Allow All`.
   - *(Tùy chọn)* **Adapter 2**: `NAT` hoặc `Host-Only` để bạn truy cập Web UI từ máy thật dễ dàng.
3. Đặt IP tĩnh cho Adapter 1 (`lan-deploy-lab`):
   - IP: **`192.168.50.1`**
   - Subnet Mask: **`255.255.255.0`**
4. Chép đủ thư mục dự án `lan-deploy` vào Server VM gồm:
   - `dist/lan-deploy-server.exe` (hoặc `lan-deploy-server-linux-amd64`)
   - `bootassets/` (đã có `undionly.kpxe`, `shimx64.efi`, `grubx64.efi`, `vmlinuz`, `initramfs.cpio.gz`, và `bootassets/bcd/bcd_*.template`)
   - `plugins/terabyte/imagel` (file bản quyền của công ty)
   - `images/NVT.TBI` (file ảnh ổ `C:` 100 GB của công ty)

### 3. Chạy Server ở chế độ Standalone DHCP trên mạng lab

Trên Server VM (Run as Administrator trên Windows, hoặc `sudo` trên Linux):

```powershell
# Trên Windows Server VM:
.\dist\lan-deploy-server.exe -mode standalone -ip 192.168.50.1 `
  -pool-start 192.168.50.50 -pool-end 192.168.50.150 -mask 255.255.255.0 -http-port 8080 -dir .
```

```bash
# Trên Linux Server VM:
sudo ./dist/lan-deploy-server-linux-amd64 -mode standalone -ip 192.168.50.1 \
  -pool-start 192.168.50.50 -pool-end 192.168.50.150 -mask 255.255.255.0 -http-port 8080 -dir .
```

### 4. Boot & kiểm chứng cả 2 chuẩn với cùng 1 file `NVT.TBI`

1. Bật cả 2 máy `LanDeploy-Client-Legacy-HP6000` và `LanDeploy-Client-UEFI`.
2. Xác nhận:
   - Máy Legacy tải `undionly.kpxe` → `vmlinuz` + `initramfs.cpio.gz` → báo danh lên Dashboard.
   - Máy UEFI tải `shimx64.efi` → `grubx64.efi` → `vmlinuz` + `initramfs.cpio.gz` → báo danh lên Dashboard.
3. Mở **`http://192.168.50.1:8080`**, chọn cùng 1 file ảnh **`NVT.TBI`** cho cả 2 máy và bấm duyệt bung.
4. Sau khi hoàn tất 100% và máy tự khởi động lại, đổi thứ tự boot (hoặc bấm phím bỏ qua PXE để boot từ ổ cứng) và kiểm tra **cả 2 máy ảo đều vào thẳng màn hình Windows** không lỗi `0xc000000e` hay `Missing Operating System`!

---

## Giai đoạn 3: Test trên VMware Workstation

Nếu bạn quen dùng VMware Workstation trên Windows:

1. Mở **Edit → Virtual Network Editor** (chạy quyền Admin):
   - Chọn **VMnet1 (Host-Only)** (hoặc tạo mới **VMnet2 Host-Only**).
   - **Bỏ tick** ô **"Use local DHCP service to distribute IP address to VMs"** để tránh VMware DHCP tranh quyền với `lan-deploy-server`.
   - Ghi nhận IP adapter Host-Only trên máy thật (ví dụ `192.168.88.1`, mask `255.255.255.0`).
2. Tạo 2 máy ảo Client (RAM 2 GB, ổ cứng 120 GB SCSI/SATA, Network Adapter gắn vào đúng VMnet Host-Only vừa cấu hình):
   - **VM 1 (Legacy BIOS)**: Settings → Options → Advanced → Firmware type = **BIOS**.
   - **VM 2 (UEFI)**: Settings → Options → Advanced → Firmware type = **UEFI** (có thể tick thêm **Enable secure boot** để test `shimx64.efi` + `grubx64.efi`!).
3. Chạy `lan-deploy-server.exe` ngay trên máy thật Windows (Admin), bind đúng IP của VMnet Host-Only:
   ```powershell
   .\dist\lan-deploy-server.exe -mode standalone -ip 192.168.88.1 `
     -pool-start 192.168.88.50 -pool-end 192.168.88.150 -mask 255.255.255.0 -http-port 8080 -dir .
   ```
4. Bật từng VM, nhấn `Esc` (hoặc `F12`) khi khởi động để chọn **Network Boot from Intel E1000 / EFI Network**, sau đó duyệt bung trên `http://192.168.88.1:8080`.

---

## Giai đoạn 4: Test nhanh trên Linux bằng QEMU/KVM (`test-qemu-pxe.sh`)

Cài đặt QEMU và OVMF trên Debian/Ubuntu:

```bash
sudo apt-get update && sudo apt-get install -y qemu-system-x86 qemu-utils ovmf
```

### Chế độ A: Direct Boot (nhanh nhất, không cần root hay cấu hình Bridge)

Test trực tiếp nhân `bootassets/vmlinuz` + `bootassets/initramfs.cpio.gz` + `lan-deploy-agent` nối tới Server chạy `-no-pxe` trên máy host (`10.0.2.2` là địa chỉ máy host bên trong QEMU user-net):

```bash
# Terminal 1: Chạy server trên máy host
./dist/lan-deploy-server-linux-amd64 -no-pxe -http-port 8080 -dir .

# Terminal 2: Boot máy ảo Legacy BIOS (thêm --dry-run nếu muốn thử an toàn trước)
./scripts/vm-testbed/test-qemu-pxe.sh legacy --direct-boot --server http://10.0.2.2:8080 --dry-run

# Hoặc boot máy ảo UEFI OVMF để bung thật vào file qcow2 120 GB:
./scripts/vm-testbed/test-qemu-pxe.sh uefi --direct-boot --server http://10.0.2.2:8080 --reset-disk
```

### Chế độ B: Full PXE thật qua Linux Bridge (`br-landeploy`)

Tạo nhanh một Linux bridge cách ly để test full ProxyDHCP/Standalone DHCP + TFTP + HTTP PXE:

```bash
# 1. Tạo bridge cách ly trên Linux
sudo ip link add name br-landeploy type bridge
sudo ip addr add 192.168.55.1/24 dev br-landeploy
sudo ip link set br-landeploy up

# 2. Cho phép qemu-bridge-helper dùng br-landeploy (chỉ làm 1 lần)
sudo mkdir -p /etc/qemu
echo "allow br-landeploy" | sudo tee -a /etc/qemu/bridge.conf

# 3. Chạy lan-deploy-server ở chế độ standalone trên br-landeploy
sudo ./dist/lan-deploy-server-linux-amd64 -mode standalone -ip 192.168.55.1 \
  -pool-start 192.168.55.50 -pool-end 192.168.55.150 -mask 255.255.255.0 -http-port 8080 -dir .

# 4. Khởi động máy ảo QEMU PXE (Legacy BIOS hoặc UEFI + Secure Boot)
./scripts/vm-testbed/test-qemu-pxe.sh legacy --bridge br-landeploy --reset-disk
./scripts/vm-testbed/test-qemu-pxe.sh uefi --bridge br-landeploy --secboot --reset-disk
```

---

## Checklist nghiệm thu trước khi mang ra phòng máy HP Compaq 6000 Pro

- [ ] Máy ảo Legacy BIOS nhận đúng `undionly.kpxe`, tải xong `initramfs.cpio.gz` và hiện trên Dashboard.
- [ ] Máy ảo UEFI (bật Secure Boot) nhận đúng `shimx64.efi` → `grubx64.efi` không bị báo lỗi `Security Violation`.
- [ ] Cùng 1 file ảnh `NVT.TBI` (ổ `C:` 100 GB MBR) bung thành công lên **cả ổ 120 GB Legacy/MBR lẫn ổ 120 GB UEFI/GPT**.
- [ ] Sau khi bung xong và reboot từ ổ cứng, Windows khởi động bình thường trên cả 2 chuẩn (xác nhận `bcd_legacy.template` và `bcd_uefi.template` vá chuẩn xác).
- [ ] Hostname máy tính và ngày giờ hệ thống được áp dụng đúng theo cấu hình trên Dashboard.
- [ ] Cơ chế **Approve-to-Deploy** chặn không cho tự bung khi chưa nhấn duyệt; **Smart Concurrency Queue** xếp hàng mượt khi bung nhiều máy cùng lúc.
