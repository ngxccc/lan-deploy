# lan-deploy Makefile (Go 1.27, zero external Go dependencies; Vite+React Web UI via Bun)

DIST_DIR := dist
RUNTIME_DIR ?= .runtime
MCAST ?= 230.0.0.1:1234
VM_ARGS ?=

.PHONY: all build build-webui win linux test test-race test-webui test-checks vet fmt fmt-check lint lint-go \
        bootassets initramfs verify-transports run-dev dry-run-agent-legacy dry-run-agent-uefi \
        vm-lab-legacy vm-lab-uefi vm-vbox clean help

all: build

help:
	@echo "lan-deploy build & test targets:"
	@echo "  make build                 Build Web UI + unified Windows & Linux binaries into dist/"
	@echo "  make build-webui           Build Vite + React Web UI into internal/server/webui/dist/"
	@echo "  make win                   Build Web UI + Windows amd64 binary (dist/lan-deploy.exe)"
	@echo "  make linux                 Build Web UI + static Linux amd64 binary (dist/lan-deploy)"
	@echo "  make test                  Run Go unit tests"
	@echo "  make test-webui            Run Web UI TypeScript typecheck & Bun unit tests"
	@echo "  make test-race             Run Go race detector on concurrency-critical packages"
	@echo "  make vet                   Run go vet across all packages"
	@echo "  make fmt                   Format all Go files (gofumpt + goimports via golangci-lint, or gofmt -s)"
	@echo "  make fmt-check             Verify all Go files match gofmt -s and gofumpt/goimports"
	@echo "  make lint                  Run architecture guardrails (scripts/check-architecture.ts)"
	@echo "  make lint-go               Run golangci-lint v2 (Linux + Windows cross-check)"
	@echo "  make test-checks           Run guardrail unit & integration tests (bun test scripts/)"
	@echo "  make bootassets            Download/extract PXE boot assets (Debian/Ubuntu)"
	@echo "  make initramfs             Build minimal Alpine initramfs (auto-trims host /lib/modules on Linux)"
	@echo "  make verify-transports    Verify real Samba SMB mount & Native Go Multicast on Linux"
	@echo "  make run-dev               Run server in HTTP/UI-only mode (-no-pxe) on :8080"
	@echo "  make dry-run-agent-legacy  Simulate Legacy BIOS agent against local server"
	@echo "  make dry-run-agent-uefi    Simulate UEFI agent against local server"
	@echo "  make vm-lab-legacy         Launch QEMU Legacy BIOS client VM on mcast PXE lab"
	@echo "  make vm-lab-uefi           Launch QEMU UEFI client VM (e1000) on mcast PXE lab"
	@echo "  make vm-vbox               Create isolated VirtualBox test VMs (lan-deploy-lab)"
	@echo "  make clean                 Remove dist/ build outputs"

build-webui:
	cd webui && ./node_modules/.bin/vite build

build: build-webui
	@./scripts/build-all.sh all

win: build-webui
	@./scripts/build-all.sh win

linux: build-webui
	@./scripts/build-all.sh linux

test:
	go test -v ./...

test-webui:
	cd webui && ./node_modules/.bin/tsc -p tsconfig.json --noEmit && bun test

test-race:
	go test -race -p 1 -count=1 ./internal/server ./internal/mcast ./internal/winagent ./internal/app ./internal/contract ./internal/agent ./internal/deploy ./internal/pxe ./internal/netdiag ./internal/desktop

vet:
	go vet ./...

fmt:
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint fmt cmd internal scripts/checks/goast; else gofmt -s -w cmd internal scripts/checks/goast; fi

fmt-check:
	@unformatted="$$(gofmt -s -l cmd internal scripts/checks/goast)"; if [ -n "$$unformatted" ]; then echo "Unformatted Go files (run 'make fmt'):"; echo "$$unformatted"; exit 1; fi
	@if command -v golangci-lint >/dev/null 2>&1; then diff_out="$$(golangci-lint fmt --diff cmd internal scripts/checks/goast)"; if [ -n "$$diff_out" ]; then echo "Go files need gofumpt/goimports formatting (run 'make fmt'):"; echo "$$diff_out"; exit 1; fi; fi

lint:
	bun scripts/check-architecture.ts

lint-go:
	golangci-lint run ./...
	GOOS=windows CGO_ENABLED=0 golangci-lint run ./...

test-checks:
	bun test scripts/

bootassets:
	./scripts/fetch-bootassets.sh

initramfs: linux
	@if [ -z "$(KERNEL_MODULES_DIR)" ] && [ "$$(uname -s)" = "Linux" ] && [ -f "/lib/modules/$$(uname -r)/modules.dep" ] && PATH="$$PATH:/usr/sbin:/sbin" command -v depmod >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1; then \
		TRIM_ROOT="$$(mktemp -d)"; \
		trap 'rm -rf "$$TRIM_ROOT"' EXIT; \
		TRIM_MOD="$$(./scripts/trim-kernel-modules.sh --src "/lib/modules/$$(uname -r)" --out "$$TRIM_ROOT" --require "" --print-path)"; \
		./scripts/build-initramfs.sh --modules-dir "$$TRIM_MOD"; \
	else \
		KERNEL_MODULES_DIR="$(KERNEL_MODULES_DIR)" ./scripts/build-initramfs.sh; \
	fi

verify-transports:
	./scripts/vm-testbed/verify-transports.sh all

run-dev:
	go run ./cmd/lan-deploy init -dir $(RUNTIME_DIR)
	go run ./cmd/lan-deploy server -no-pxe -http-port 8080 -dir $(RUNTIME_DIR)

dry-run-agent-legacy:
	go run ./cmd/lan-deploy agent -server http://127.0.0.1:8080 -dry-run -mock-firmware legacy

dry-run-agent-uefi:
	go run ./cmd/lan-deploy agent -server http://127.0.0.1:8080 -dry-run -mock-firmware uefi

vm-lab-legacy:
	./scripts/vm-testbed/test-qemu-pxe.sh legacy --mcast $(MCAST) --disk-bus sata $(VM_ARGS)

vm-lab-uefi:
	./scripts/vm-testbed/test-qemu-pxe.sh uefi --mcast $(MCAST) --nic e1000 --disk-bus sata $(VM_ARGS)

vm-vbox:
	./scripts/vm-testbed/setup-virtualbox-lab.sh

clean:
	rm -rf $(DIST_DIR)
