# ==============================================================================
# BEETLE BOX - MAKEFILE
# ==============================================================================
# Usage:
#   make build            - Build host CLI binary (bin/beetle)
#   make build-guest      - Build static Linux ARM64 guest binary
#   make build-base-image - Build reproducible Linux ARM64 base image (BASE_IMAGE, INSTALL_AGENTS)
#   make compile-release  - Compile stripped host release binary into dist/
#   make compile-guest    - Compile stripped static Linux ARM64 guest binary
#   make run              - Build and run the host CLI (pass ARGS="...")
#   make test             - Run Go unit tests
#   make test-race        - Run Go tests with the race detector
#   make test-cover       - Run race tests and report per-function coverage
#   make test-arch        - Verify default-deny package import boundaries
#   make test-integration - Run integration gate tests
#   make lint             - Run go vet static analysis
#   make fix-all          - Run formatters and auto-fix linters
#   make check-all        - Run lint and architecture boundary checks
#   make pre-commit       - Run fast local verification before committing
#   make ci               - Run full CI verification pipeline
#   make install-hooks    - Activate repository git hooks (.githooks/)
#   make clean            - Remove build, release, and coverage artifacts
# ==============================================================================

# ------------------------------------------------------------------------------
# CONFIGURATION
# ------------------------------------------------------------------------------
BINARY_NAME = beetle
GUEST_BINARY_NAME = beetle-guest-linux-arm64
BIN_DIR = bin
DIST_DIR = dist

VERSION ?= $(shell git describe --tags --dirty 2>/dev/null || echo "v0.0.1-dev")
BUILDTIME := $(shell date '+%Y-%m-%dT%T%z')

GOFLAGS = -ldflags "-X main.version=$(VERSION) -X main.buildTime=$(BUILDTIME)"
RELEASEFLAGS = -ldflags "-s -w -X main.version=$(VERSION) -X main.buildTime=$(BUILDTIME)"

# Optional arguments forwarded by `make run ARGS="..."`
ARGS ?=

# Optional arguments for `make build-base-image`
BASE_IMAGE ?= beetle-box/base:latest
INSTALL_AGENTS ?= none

# ==============================================================================
# BUILD & RUN
# ==============================================================================

.PHONY: build
build:
	@echo "Building $(BINARY_NAME) ($(VERSION))..."
	@mkdir -p $(BIN_DIR)
	go build $(GOFLAGS) -o $(BIN_DIR)/$(BINARY_NAME) ./cmd/beetle

.PHONY: build-guest
build-guest:
	@echo "Building static guest binary $(GUEST_BINARY_NAME) ($(VERSION))..."
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GOFLAGS) -o $(BIN_DIR)/$(GUEST_BINARY_NAME) ./cmd/beetle-guest

.PHONY: build-base-image
build-base-image:
	@echo "Building base image $(BASE_IMAGE) (INSTALL_AGENTS=$(INSTALL_AGENTS))..."
	container build --arch arm64 -t $(BASE_IMAGE) --build-arg INSTALL_AGENTS=$(INSTALL_AGENTS) -f images/base/Dockerfile images/base

.PHONY: compile-release
compile-release:
	@echo "Compiling release binary $(BINARY_NAME)-$(VERSION)..."
	@mkdir -p $(DIST_DIR)
	go build $(RELEASEFLAGS) -o $(DIST_DIR)/$(BINARY_NAME)-$(VERSION) ./cmd/beetle

.PHONY: compile-guest
compile-guest:
	@echo "Compiling static release guest binary $(BINARY_NAME)-guest-$(VERSION)-linux-arm64..."
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(RELEASEFLAGS) -o $(DIST_DIR)/$(BINARY_NAME)-guest-$(VERSION)-linux-arm64 ./cmd/beetle-guest

.PHONY: run
run: build
	@echo "Running $(BINARY_NAME)..."
	./$(BIN_DIR)/$(BINARY_NAME) $(ARGS)

.PHONY: version
version:
	@echo $(VERSION)

.PHONY: clean
clean:
	@echo "Cleaning build and coverage artifacts..."
	rm -rf $(BIN_DIR) $(DIST_DIR) coverage.out

# ==============================================================================
# TESTING & ARCHITECTURE
# ==============================================================================

.PHONY: test
test:
	@echo "Running unit tests..."
	go test ./...

.PHONY: test-race
test-race:
	@echo "Running tests with the race detector..."
	go test -race -timeout 10m ./...

.PHONY: test-cover
test-cover:
	@echo "Running race tests with coverage..."
	go test -race -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

.PHONY: test-arch
test-arch:
	@echo "Verifying package architecture boundaries..."
	go test -v -run 'TestArchitectureDependencies|TestCheckImportRuleNegative' ./internal

.PHONY: test-integration
test-integration:
	@echo "Running integration gate tests..."
	go test -race -tags=integration ./test/gates/...

# ==============================================================================
# UTILITIES AND LINTING
# ==============================================================================

.PHONY: lint
lint:
	@echo "Running go vet..."
	go vet ./...

.PHONY: golangci-lint
golangci-lint:
	@echo "Running golangci-lint..."
	golangci-lint run --timeout 5m -v

.PHONY: lint-fix
lint-fix:
	@echo "Running golangci-lint with auto-fix..."
	golangci-lint run --timeout 5m --fix -v

.PHONY: install-tools
install-tools:
	@echo "Installing Go formatting and linting tools..."
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0
	go install golang.org/x/tools/cmd/goimports@latest
	go install github.com/segmentio/golines@latest

.PHONY: fix-imports
fix-imports:
	@echo "Organizing Go imports..."
	goimports -w .

.PHONY: format-code
format-code:
	@echo "Formatting Go code with golines..."
	golines -w .

.PHONY: fix-all
fix-all: fix-imports lint-fix format-code
	@echo "Applied all automatic fixes."

.PHONY: install-hooks
install-hooks:
	@echo "Installing repository git hooks..."
	chmod +x .githooks/commit-msg .githooks/pre-commit
	git config core.hooksPath .githooks

.PHONY: check-docs
check-docs:
	@if [ -f scripts/check_docs.py ]; then \
		echo "Checking local documentation consistency..."; \
		python3 scripts/check_docs.py; \
	else \
		echo "Skipping check-docs (local scripts/check_docs.py not present)."; \
	fi

.PHONY: check-all
check-all: lint test-arch
	@echo "All static and architecture checks completed."

.PHONY: pre-commit
pre-commit: lint test-arch test-race
	@echo "Pre-commit checks passed."

.PHONY: ci
ci: lint test-arch test-race build build-guest
	@echo "CI pipeline completed."
