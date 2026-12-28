APP_NAME = ygg
CMD_PATH = ./cmd/ygg
BIN_DIR = ./bin
INSTALL_DIR ?= $(HOME)/.local/libexec/arcana-dev/yggdrasil/bin
HELPER_GOARCH ?= amd64
HELPER_BIN_DIR ?= $(BIN_DIR)/helpers/linux-$(HELPER_GOARCH)
HELPER_INSTALL_DIR ?=
RECEIVE_HELPER = ygg-handoff-helper
COLLECT_HELPER = ygg-handoff-collect-helper

LAZYGIT_ARCHIVE ?= $(shell go env GOMODCACHE)/cache/download/github.com/jesseduffield/lazygit/@v/v0.68.0.zip
VENDOR_SCRATCH_ROOT ?= $(if $(TMPDIR),$(TMPDIR),$(HOME)/.cache/agent-test-runs)

.PHONY: all build build-all build-helpers helper-digests install install-helpers check check-git-ui check-vendor record-vendor-patch test fmt clean clean-helpers

all: install

build:
	@mkdir -p "$(BIN_DIR)"
	go build -o "$(BIN_DIR)/$(APP_NAME)" "$(CMD_PATH)"

# Helpers run on the explicitly selected Linux destination, not on the Mac
# producer. Cross-building does not install, qualify or deploy either helper.
build-helpers:
	@case "$(HELPER_GOARCH)" in amd64|arm64) ;; *) printf '%s\n' 'HELPER_GOARCH must be amd64 or arm64' >&2; exit 2 ;; esac
	@mkdir -p "$(HELPER_BIN_DIR)"
	GOTOOLCHAIN=local GOOS=linux GOARCH="$(HELPER_GOARCH)" CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o "$(HELPER_BIN_DIR)/$(RECEIVE_HELPER)" ./cmd/ygg-handoff-helper
	GOTOOLCHAIN=local GOOS=linux GOARCH="$(HELPER_GOARCH)" CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o "$(HELPER_BIN_DIR)/$(COLLECT_HELPER)" ./cmd/ygg-handoff-collect-helper

build-all: build build-helpers

helper-digests: build-helpers
	@if command -v sha256sum >/dev/null 2>&1; then \
		sha256sum "$(HELPER_BIN_DIR)/$(RECEIVE_HELPER)" "$(HELPER_BIN_DIR)/$(COLLECT_HELPER)"; \
	elif command -v shasum >/dev/null 2>&1; then \
		shasum -a 256 "$(HELPER_BIN_DIR)/$(RECEIVE_HELPER)" "$(HELPER_BIN_DIR)/$(COLLECT_HELPER)"; \
	else printf '%s\n' 'An existing sha256sum or shasum is required; nothing is installed automatically' >&2; exit 2; fi

install: build
	@mkdir -p "$(INSTALL_DIR)"
	install -m 0755 "$(BIN_DIR)/$(APP_NAME)" "$(INSTALL_DIR)/$(APP_NAME)"

# Local copying only, and only to an explicit destination. No SSH, sudo,
# account/configuration changes or helper activation is performed.
install-helpers: build-helpers
	@case "$(HELPER_INSTALL_DIR)" in /*) ;; *) printf '%s\n' 'Set an explicit absolute HELPER_INSTALL_DIR; no destination is guessed' >&2; exit 2 ;; esac
	@mkdir -p "$(HELPER_INSTALL_DIR)"
	install -m 0755 "$(HELPER_BIN_DIR)/$(RECEIVE_HELPER)" "$(HELPER_INSTALL_DIR)/$(RECEIVE_HELPER)"
	install -m 0755 "$(HELPER_BIN_DIR)/$(COLLECT_HELPER)" "$(HELPER_INSTALL_DIR)/$(COLLECT_HELPER)"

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

clean-helpers:
	rm -f "$(HELPER_BIN_DIR)/$(RECEIVE_HELPER)" "$(HELPER_BIN_DIR)/$(COLLECT_HELPER)"
