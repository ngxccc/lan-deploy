#!/usr/bin/env bash
set -euo pipefail

# Provision an isolated VirtualBox PXE lab with 2 Client VMs attached to
# Internal Network 'lan-deploy-lab' (zero risk to real office/school LAN):
#   1. LanDeploy-Client-Legacy-HP6000 (Legacy BIOS, 120 GB dynamic VDI, PXE boot enabled)
#   2. LanDeploy-Client-UEFI          (UEFI EFI,    120 GB dynamic VDI, PXE boot enabled)
#
# Usage:
#   ./scripts/vm-testbed/setup-virtualbox-lab.sh [--recreate | --destroy | --start]

INTNET_NAME="lan-deploy-lab"
DISK_SIZE_MB="122880" # 120 GB dynamic VDI
RAM_MB="2048"
CPUS="2"

VM_LEGACY="LanDeploy-Client-Legacy-HP6000"
VM_UEFI="LanDeploy-Client-UEFI"

ACTION="create"
case "${1:-}" in
    ""|--create)   ACTION="create" ;;
    --recreate)    ACTION="recreate" ;;
    --destroy)     ACTION="destroy" ;;
    --start)       ACTION="start" ;;
    -h|--help)
        sed -n '3,11p' "$0" | sed 's/^# \{0,1\}//'
        exit 0
        ;;
    *)
        echo "Unknown option: $1" >&2
        exit 1
        ;;
esac

if ! command -v VBoxManage >/dev/null 2>&1; then
    echo "ERROR: 'VBoxManage' not found in PATH. Install VirtualBox and ensure VBoxManage is available." >&2
    exit 1
fi

DEFAULT_MACHINE_FOLDER="$(VBoxManage list systemproperties | awk -F: '/Default machine folder/ {gsub(/^[ \t]+/, "", $2); print $2}')"

vm_exists() {
    VBoxManage list vms | grep -q "\"$1\""
}

destroy_vm() {
    local name="$1"
    if vm_exists "${name}"; then
        echo "==> Removing existing VM: ${name}"
        VBoxManage controlvm "${name}" poweroff 2>/dev/null || true
        sleep 1
        VBoxManage unregistervm "${name}" --delete
    else
        echo "==> VM '${name}' does not exist; skipping removal."
    fi
}

create_client_vm() {
    local name="$1"
    local firmware="$2" # bios or efi
    local ostype="Windows10_64"

    if vm_exists "${name}"; then
        echo "==> VM '${name}' already exists (use --recreate to rebuild it)."
        return 0
    fi

    echo "==> Creating VirtualBox Client VM: ${name} (firmware=${firmware}, disk=120GB dynamic VDI)"
    VBoxManage createvm --name "${name}" --ostype "${ostype}" --register

    VBoxManage modifyvm "${name}" \
        --firmware "${firmware}" \
        --memory "${RAM_MB}" \
        --cpus "${CPUS}" \
        --vram 32 \
        --graphicscontroller vboxsvga \
        --ioapic on \
        --rtcuseutc off \
        --boot1 net \
        --boot2 disk \
        --boot3 none \
        --boot4 none \
        --nic1 intnet \
        --intnet1 "${INTNET_NAME}" \
        --nictype1 82540EM \
        --cableconnected1 on \
        --nicpromisc1 allow-all

    local vm_dir="${DEFAULT_MACHINE_FOLDER}/${name}"
    local vdi_path="${vm_dir}/${name}.vdi"
    mkdir -p "${vm_dir}"

    VBoxManage createmedium disk --filename "${vdi_path}" --size "${DISK_SIZE_MB}" --format VDI --variant Standard
    VBoxManage storagectl "${name}" --name "SATA" --add sata --controller IntelAhci --portcount 2 --bootable on
    VBoxManage storageattach "${name}" --storagectl "SATA" --port 0 --device 0 --type hdd --medium "${vdi_path}"

    echo "    -> Created '${name}' on Internal Network '${INTNET_NAME}' (PXE boot first)."
}

case "${ACTION}" in
    destroy)
        destroy_vm "${VM_LEGACY}"
        destroy_vm "${VM_UEFI}"
        echo "==> Lab VMs destroyed."
        ;;
    recreate)
        destroy_vm "${VM_LEGACY}"
        destroy_vm "${VM_UEFI}"
        create_client_vm "${VM_LEGACY}" "bios"
        create_client_vm "${VM_UEFI}" "efi"
        ;;
    create)
        create_client_vm "${VM_LEGACY}" "bios"
        create_client_vm "${VM_UEFI}" "efi"
        ;;
    start)
        echo "==> Starting both VirtualBox lab clients..."
        VBoxManage startvm "${VM_LEGACY}" --type gui
        VBoxManage startvm "${VM_UEFI}" --type gui
        exit 0
        ;;
esac

echo ""
echo "=================================================================="
echo " VirtualBox Isolated Lab Ready (Internal Network: ${INTNET_NAME})"
echo "=================================================================="
echo " Client 1 (Legacy BIOS): ${VM_LEGACY} (120 GB dynamic VDI)"
echo " Client 2 (UEFI GPT)   : ${VM_UEFI} (120 GB dynamic VDI)"
echo ""
echo " Next steps:"
echo "   1. Attach your Server VM (Windows or Linux) to Internal Network '${INTNET_NAME}'"
echo "      with a static IP such as 192.168.50.1 / 255.255.255.0."
echo "   2. Start lan-deploy-server in Standalone DHCP mode on that isolated network:"
echo "        lan-deploy-server -mode standalone -ip 192.168.50.1 \\"
echo "          -pool-start 192.168.50.50 -pool-end 192.168.50.150 -mask 255.255.255.0"
echo "   3. Boot '${VM_LEGACY}' and '${VM_UEFI}' (or run: $0 --start)."
echo "   4. Open http://192.168.50.1:8080 to approve and test deploying your .tbi image!"
