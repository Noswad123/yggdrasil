APP_NAME = ygg
CMD_PATH = ./cmd/ygg
BIN_DIR = ./bin
INSTALL_DIR ?= $(HOME)/.local/libexec/arcana-dev/yggdrasil/bin
LAZYGIT_ARCHIVE ?= $(shell go env GOMODCACHE)/cache/download/github.com/jesseduffield/lazygit/@v/v0.68.0.zip
VENDOR_SCRATCH_ROOT ?= $(if $(TMPDIR),$(TMPDIR),$(HOME)/.cache/agent-test-runs)

.PHONY: all build install check check-git-ui check-vendor record-vendor-patch test fmt clean

all: install

build:
	@mkdir -p "$(BIN_DIR)"
	go build -o "$(BIN_DIR)/$(APP_NAME)" "$(CMD_PATH)"

install: build
	@mkdir -p "$(INSTALL_DIR)"
	install -m 0755 "$(BIN_DIR)/$(APP_NAME)" "$(INSTALL_DIR)/$(APP_NAME)"

check: check-vendor
	go test ./...
	$(MAKE) check-git-ui
	python3 -B -m unittest discover -s scripts -p 'test_*.py'

check-git-ui:
	just --justfile third_party/lazygit/justfile unit-test

check-vendor:
	GOTOOLCHAIN=local go mod download github.com/jesseduffield/lazygit@v0.68.0
	python3 -B scripts/vendor_lazygit.py check --archive "$(LAZYGIT_ARCHIVE)" --scratch-root "$(VENDOR_SCRATCH_ROOT)"

record-vendor-patch:
	python3 -B scripts/vendor_lazygit.py record-patch --archive "$(LAZYGIT_ARCHIVE)" --scratch-root "$(VENDOR_SCRATCH_ROOT)"
	$(MAKE) check-vendor

test: check

fmt:
	gofmt -w cmd internal

clean:
	rm -f "$(BIN_DIR)/$(APP_NAME)"
