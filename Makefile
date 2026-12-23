BIN_NAME := agyctl
INSTALL_DIR := $(HOME)/.local/bin

.PHONY: build test install clean bridge-deps bridge-check bridge-install

build:
	mkdir -p bin
	go build -o bin/$(BIN_NAME) ./cmd/agyctl

test:
	go test -v ./...

install: build
	mkdir -p "$(INSTALL_DIR)"
	@temp_bin=$$(mktemp "$(INSTALL_DIR)/.agyctl-XXXXXX") && \
		trap 'rm -f "$$temp_bin"' EXIT && \
		install -m 755 "bin/$(BIN_NAME)" "$$temp_bin" && \
		mv -f "$$temp_bin" "$(INSTALL_DIR)/$(BIN_NAME)"
	@echo "Installed $(INSTALL_DIR)/$(BIN_NAME)"

bridge-deps:
	cd paseo-bridge && npm ci

bridge-check:
	cd paseo-bridge && npm run typecheck

bridge-install: bridge-deps bridge-check
	paseo plugin install "$(CURDIR)/paseo-bridge"

clean:
	rm -rf bin
