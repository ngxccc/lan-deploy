# lan-deploy Makefile (Go 1.19, zero external dependencies)

MODULE := lan-deploy
DIST_DIR := dist
SERVER_WIN := $(DIST_DIR)/lan-deploy-server.exe
SERVER_LINUX := $(DIST_DIR)/lan-deploy-server-linux-amd64
AGENT_LINUX := $(DIST_DIR)/lan-deploy-agent-linux-amd64
LDFLAGS := -s -w

.PHONY: all build server-win server-linux agent-linux test vet \
        bootassets initramfs run-dev dry-run-agent-legacy dry-run-agent-uefi \
        vm-qemu-legacy vm-qemu-uefi vm-vbox clean help

all: build

help:
	@echo "lan-deploy build & test targets:"
	@echo "  make build                 Build all server & agent binaries into dist/"
	@echo "  make server-win            Build Windows amd64 server (dist/lan-deploy-server.exe)"
	@echo "  make server-linux          Build Linux amd64 server (dist/lan-deploy-server-linux-amd64)"
	@echo "  make agent-linux           Build static Linux amd64 agent (dist/lan-deploy-agent-linux-amd64)"
	@echo "  make test                  Run Go unit tests"
	@echo "  make vet                   Run go vet across all packages"
	@echo "  make bootassets            Download/extract PXE boot assets (Debian/Ubuntu)"
	@echo "  make initramfs             Build minimal Alpine initramfs (bootassets/initramfs.cpio.gz)"
	@echo "  make run-dev               Run server in HTTP/UI-only mode (-no-pxe) on :8080"
	@echo "  make dry-run-agent-legacy  Simulate Legacy BIOS agent against local server"
	@echo "  make dry-run-agent-uefi    Simulate UEFI agent against local server"
	@echo "  make vm-qemu-legacy        Launch QEMU Legacy BIOS test VM"
	@echo "  make vm-qemu-uefi          Launch QEMU UEFI OVMF test VM"
	@echo "  make vm-vbox               Create isolated VirtualBox test VMs (lan-deploy-lab)"
	@echo "  make clean                 Remove dist/ build outputs"

build:
	@./scripts/build-all.sh

$(DIST_DIR):
	@mkdir -p $(DIST_DIR)

server-win: $(DIST_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(SERVER_WIN) ./cmd/server

server-linux: $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(SERVER_LINUX) ./cmd/server

agent-linux: $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o $(AGENT_LINUX) ./cmd/agent

test:
	go test -v ./...

vet:
	go vet ./...

bootassets:
	./scripts/fetch-bootassets.sh

initramfs: agent-linux
	./scripts/build-initramfs.sh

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
