# lan-deploy Makefile (Go 1.19, zero external dependencies)

DIST_DIR := dist

.PHONY: all build server-win server-linux agent-linux test test-webui vet \
        bootassets initramfs verify-fast-deploy run-dev dry-run-agent-legacy dry-run-agent-uefi \
        vm-qemu-legacy vm-qemu-uefi vm-vbox clean help

all: build

help:
	@echo "lan-deploy build & test targets:"
	@echo "  make build                 Build all server & agent binaries into dist/"
	@echo "  make server-win            Build Windows amd64 server (dist/lan-deploy-server.exe)"
	@echo "  make server-linux          Build Linux amd64 server (dist/lan-deploy-server-linux-amd64)"
	@echo "  make agent-linux           Build static Linux amd64 agent (dist/lan-deploy-agent-linux-amd64)"
	@echo "  make test                  Run Go unit tests"
	@echo "  make test-webui            Run Web UI Node.js unit tests (zero dependencies)"
	@echo "  make vet                   Run go vet across all packages"
	@echo "  make bootassets            Download/extract PXE boot assets (Debian/Ubuntu)"
	@echo "  make initramfs             Build minimal Alpine initramfs (auto-trims host /lib/modules on Linux)"
	@echo "  make verify-fast-deploy    Verify real Samba SMB mount & udpcast Multicast loopback on Linux"
	@echo "  make run-dev               Run server in HTTP/UI-only mode (-no-pxe) on :8080"
	@echo "  make dry-run-agent-legacy  Simulate Legacy BIOS agent against local server"
	@echo "  make dry-run-agent-uefi    Simulate UEFI agent against local server"
	@echo "  make vm-qemu-legacy        Launch QEMU Legacy BIOS test VM"
	@echo "  make vm-qemu-uefi          Launch QEMU UEFI OVMF test VM"
	@echo "  make vm-vbox               Create isolated VirtualBox test VMs (lan-deploy-lab)"
	@echo "  make clean                 Remove dist/ build outputs"

build:
	@./scripts/build-all.sh all

server-win:
	@./scripts/build-all.sh server-win

server-linux:
	@./scripts/build-all.sh server-linux

agent-linux:
	@./scripts/build-all.sh agent-linux

test:
	go test -v ./...

test-webui:
	node --test internal/server/webui/app.test.js

vet:
	go vet ./...

bootassets:
	./scripts/fetch-bootassets.sh

initramfs: agent-linux
	@if [ -z "$(KERNEL_MODULES_DIR)" ] && [ "$$(uname -s)" = "Linux" ] && [ -f "/lib/modules/$$(uname -r)/modules.dep" ] && PATH="$$PATH:/usr/sbin:/sbin" command -v depmod >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1; then \
		TRIM_ROOT="$$(mktemp -d)"; \
		trap 'rm -rf "$$TRIM_ROOT"' EXIT; \
		TRIM_MOD="$$(./scripts/trim-kernel-modules.sh --src "/lib/modules/$$(uname -r)" --out "$$TRIM_ROOT" --require "" --print-path)"; \
		./scripts/build-initramfs.sh --modules-dir "$$TRIM_MOD"; \
	else \
		KERNEL_MODULES_DIR="$(KERNEL_MODULES_DIR)" ./scripts/build-initramfs.sh; \
	fi

verify-fast-deploy:
	./scripts/vm-testbed/verify-fast-deploy.sh all

run-dev:
	go run ./cmd/server -no-pxe -http-port 8080 -dir .

dry-run-agent-legacy:
	go run ./cmd/agent -server http://127.0.0.1:8080 -dry-run -mock-firmware legacy

dry-run-agent-uefi:
	go run ./cmd/agent -server http://127.0.0.1:8080 -dry-run -mock-firmware uefi

vm-qemu-legacy:
	./scripts/vm-testbed/test-qemu-pxe.sh legacy

vm-qemu-uefi:
	./scripts/vm-testbed/test-qemu-pxe.sh uefi

vm-vbox:
	./scripts/vm-testbed/setup-virtualbox-lab.sh

clean:
	rm -rf $(DIST_DIR)
