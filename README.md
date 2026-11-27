# Beetle Box

A macOS-local AI coding sandbox for Apple Silicon built on Apple `container`, with isolated Git snapshots, review-before-host-write-back diffs, and fail-closed network and Keychain boundaries.

## Tech Stack

| Component | Technology |
|-----------|------------|
| Host CLI & Core | Go 1.27+ (stdlib-only core) |
| Interactive TUI | Bubble Tea (planned, native TTY handoff) |
| Sandbox Runtime | Apple `container` CLI (Virtualization.framework micro-VMs) |
| Guest Helper | Static Linux ARM64 Go binary (`CGO_ENABLED=0`, stdlib-only) |
| Secrets | macOS Keychain (host-only, fail-closed) |
| Testing | Go `testing` (`-race`), in-memory fakes, AST import-boundary tests |

## Quick Start

### Prerequisites

- **Go 1.27+** (unit tests, race checks, and static Linux ARM64 guest cross-compilation work on macOS and Linux)
- **Apple Silicon Mac running macOS 26+** with Apple `container` CLI (required for live micro-VM runtime execution)

### Build & Run

```bash
# Activate repository git hooks (optional for contributors)
make install-hooks

# Build the host CLI binary (bin/beetle)
make build

# Cross-compile the static Linux ARM64 guest helper (bin/beetle-guest-linux-arm64)
make build-guest

# Build and run the host CLI
make run
make run ARGS="--version"
```

### Testing & Verification

```bash
# Run the full CI pipeline (go vet, architecture tests, race tests, host + guest builds)
make ci

# Individual verification targets
make test              # Unit tests
make test-race         # Race detector suite
make test-arch         # Default-deny package import boundary tests
make test-cover        # Race tests + per-function coverage report
make test-integration  # Integration gate tests (-tags=integration)
make lint              # go vet static analysis
```

Optional local formatting and linting helpers:

```bash
make install-tools     # Install golangci-lint, goimports, and golines
make golangci-lint     # Run golangci-lint
make fix-all           # Run goimports, golangci-lint --fix, and golines
```

## Architecture

Beetle Box separates host control from untrusted guest execution behind small Go interfaces enforced at test time by `internal/arch_test.go`:

- **Fail-closed networking**: Sandboxes default to `NetworkNone` (`--network none`). Outbound traffic flows through a host Unix-socket proxy and SSRF-safe dialer, with narrow-only policy tightening (`NarrowPolicy`) and host-side credential injection so raw secrets never enter the guest.
- **Review-before-write-back**: Workspaces run inside isolated Git snapshots; diffs are computed on the host from exported guest workspace archives before any change touches the host repository.
- **Redacted secret handling**: `internal/domain.SecretValue` pointer-boxes secret material so `%v`/`%s`/`%+v` formatting and logging emit `[REDACTED]`.
- **Testable ports & fakes**: Runtime and Keychain integrations sit behind small interfaces (`internal/runtime`, `internal/secrets`) with deterministic in-memory fakes (`runtimetest`, `secretstest`) for offline testing.

### Core Packages

| Package | Responsibility |
|---------|----------------|
| `internal/domain` | Sandbox types, `SecretValue` redaction wrapper, domain error codes, and CLI exit codes |
| `internal/state` | Sandbox state records, file-locked state store, event subscriptions, and bounded log `RingBuffer` |
| `internal/runtime` | Apple `container` lifecycle port (`Runtime`) and `runtimetest` in-memory fake |
| `internal/policy` | Allow/deny host/IP/CIDR evaluation contracts with `net/netip` addresses |
| `internal/proxy` | Host Unix-socket proxy controller and credential-injecting upstream route contracts |
| `internal/secrets` | Host-only Keychain port (`Store`) and `secretstest` in-memory fake |
| `internal/workspace` | Isolated Git snapshot creation and host-side diff/apply contracts |
| `internal/config` | Profile, approval, and guest hook configuration contracts |
| `internal/app` | Application service facade wiring ports for CLI and TUI callers |

## Project Structure

```
beetle-box/
├── cmd/
│   ├── beetle/                 # Host CLI and TUI entry point
│   └── beetle-guest/           # Static Linux ARM64 guest helper (stdlib-only)
├── internal/
│   ├── app/                    # Application service wiring
│   ├── config/                 # Profile and approval store contracts
│   ├── domain/                 # Core types, SecretValue, domain errors
│   ├── policy/                 # Network policy engine contracts
│   ├── proxy/                  # Host proxy and gateway controller contracts
│   ├── runtime/                # Runtime port + runtimetest in-memory fake
│   ├── secrets/                # Keychain port + secretstest in-memory fake
│   ├── state/                  # State store contracts and bounded RingBuffer
│   ├── workspace/              # Git snapshot and host-side diff contracts
│   └── arch_test.go            # Default-deny AST package dependency tests
├── test/
│   └── gates/                  # Security and integration gate tests (-tags=integration)
├── .githooks/                  # Pre-commit and commit-msg hygiene hooks
├── .github/workflows/ci.yml    # Ubuntu & macOS CI pipeline
├── Makefile
├── go.mod
└── README.md
```

## Roadmap

- ✅ **Wave 0** (Complete): Go module, core port interfaces, `SecretValue` & `RingBuffer`, in-memory fakes, AST import-boundary tests, and CI
- 🔲 **Wave 1**: Apple `container` runtime, `--network none` Unix-socket bridge, and Git snapshot spikes
- 🔲 **Wave 2**: Pure core engines (policy evaluation, file-locked state store, config/profile loader, workspace snapshot & host-side diff)
- 🔲 **Wave 3**: Host Unix-socket proxy, SSRF dialer, Keychain store, and credential-injecting gateway
- 🔲 **Wave 4**: Apple `container` runtime adapter, guest helper, and sandbox lifecycle reconciliation
- 🔲 **Wave 5**: Full CLI commands and Bubble Tea 4-tab TUI with native TTY handoff
- 🔲 **Wave 6**: End-to-end security gates (`G1`–`G7`) and release hardening
