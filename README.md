# Beetle Box

A macOS-local AI coding sandbox for Apple Silicon built on Apple `container`, with isolated Git snapshots, review-before-host-write-back diffs, and fail-closed network and Keychain boundaries.

## Tech Stack

| Component | Technology |
|-----------|------------|
| Host CLI & Core | Go 1.27+ (stdlib-only core) |
| Interactive TUI | Bubble Tea v2 + Lip Gloss (5-tab dashboard, native TTY handoff for shells and coding agents) |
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

# Build the reproducible Linux ARM64 base image (beetle-box/base:latest)
make build-base-image

# Bake all coding agent CLIs, or a comma-separated subset, into a custom-tagged image
make build-base-image BASE_IMAGE=beetle-box/base:agents INSTALL_AGENTS=all
make build-base-image BASE_IMAGE=beetle-box/base:agents INSTALL_AGENTS=claude,opencode

# Build and run the host CLI
make run
make run ARGS="--version"
```

`make build-base-image` builds `images/base/Dockerfile` with `container build --arch arm64` (so it needs the Apple `container` CLI and network access during the build). `BASE_IMAGE` defaults to `beetle-box/base:latest`. `INSTALL_AGENTS` defaults to `none` and accepts `none`, `all`, or a comma-separated subset of `claude`, `codex`, `gemini`, `droid`, and `opencode`. The image includes CA certificates, Git, Node.js, curl, bash, jq, ripgrep, tar, and `/workspace`, and copies no host files or secrets.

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

## Usage

### Dashboard (TUI)

Run `beetle` with no arguments in a terminal to open the dashboard:

```bash
bin/beetle
```

The dashboard opens only when stdin and stdout are both terminals and no script flag (`--no-input`, `--json`, `--format`, `--quiet`) is set. Otherwise `beetle` prints help and exits `0`, so scripts never get an interactive screen. Quitting the dashboard never stops your sandboxes.

| Tab | What it shows | Keys |
|-----|---------------|------|
| 1 Sandboxes | Cards with age, live usage, and agent/session badges; selected sandbox details at 100+ columns | `c` create · `s` start/stop · `x`/`enter` shell · `a` run/attach agent · `i` inspect · `l` logs · `g` grant credential · `R` revoke credential · `r` remove · `D` reset · `/` filter · arrows/`hjk` move |
| 2 Network & Policy | Grouped connections, proxy status, effective policy rules | `↑`/`↓` select row · `b` confirm block (narrow only) · `a` propose an exact host and port allow · `o` filter by decision · `/` search · `s` switch scope · `Esc` clear search · `j`/`k` scroll |
| 3 Changes & Export | Host-side diff, selective export, and artifact copy | `j`/`k` move · `enter` diff · `space` toggle mark · `A` mark all/none · `e` export marked files (all when none marked) · `c` copy out of `/workspace` · `C` copy into the sandbox · `esc` back from detail |
| 4 Doctor & Storage | Prerequisite checks, runtime disk usage | `c` re-run checks · `p` prune (with preview) · `g` diagnostics bundle · `j`/`k` scroll |
| 5 Profiles | Built-in and user YAML profiles, rules, revisions, and sandboxes with drift | `←`/`→` focus profiles/rules · `↑`/`↓` select · `n` copy · `a` add rule · `t`/`space` enable/disable rule · `d` confirm removal · `e` edit in `$EDITOR` |

Profile edits never change a running sandbox's pinned rules. For a stopped sandbox marked `[DRIFT]`, press `s` to review the revision diff. Press `y` to approve that exact revision and resume, or `Enter`/`n` to cancel. A copy of a built-in profile is a separate profile; it does not reassign any sandbox.

| Global keys | Action |
|-------------|--------|
| `1`–`5`, `tab` / `shift+tab` | Switch tabs |
| `ctrl+r` | Refresh the current tab |
| `ctrl+s` | Open Settings; use arrows or `j`/`k` to select, `enter` to edit, `u` to reset, or `g` for Credentials |
| `?`, `!` | Open help or the latest 50 notifications; scroll with `j`/`k` or `pgup`/`pgdn` |
| `q` / `ctrl+c` | Ask before quitting; `enter` or `n` cancels, `y` quits when no create is running |
| `ctrl+z` | Suspend the dashboard to the shell |
| `esc` | Close a dialog or dismiss an error toast when no dialog is open |

Click tabs or sandbox cards to select them, double-click a card to open its shell, and use the mouse wheel to scroll. Confirmation buttons also accept clicks; clicks elsewhere do not confirm. For keyboard confirmation, `y` removes, prunes or overwrites; reset requires typing the sandbox name. Status badges such as `[RUN]` and `[STOP]` remain readable with `NO_COLOR`. The dashboard needs at least 60 columns by 16 rows.

Sandbox cards and the details pane show agent and session badges such as `AGENT claude [RUN]`, `AGENT claude [EXIT 7]`, and `AGENT claude [IDLE]`. Press `a` on a running sandbox to run or attach an agent: if a session is already running it attaches immediately, otherwise an agent picker lists the registered presets with `[READY]` or `[NO CREDENTIAL]` based on the sandbox's granted credentials. Use `up`/`down` to choose, `enter` to start and attach, and `esc` to cancel. Press `Ctrl+]` in the attached terminal to detach while the agent keeps running; press `a` again to reattach with scrollback. With `tui.launchMode` set to `external`, `a` opens `beetle attach <id>` in `tui.externalTerminal`.

Select the last `+ New Sandbox` card and press `enter`, or click it, to open create. The details pane scrolls with `pgup`/`pgdn`. The logs view opens at the latest 500 lines: `f` toggles follow, `t` toggles timestamps, `/` filters, `g`/`G` jump to the beginning/end, and `esc` closes the viewer and stops following.

The six-step create wizard starts in your working directory. Type to filter folders, use the arrows and `enter` to open a folder (including `..`), or press `space` to use the current folder. The wizard defaults to `HEAD` and uses the configured default profile and image. `shift+tab` goes back without clearing values. Earlier steps use `enter` to advance; only Review uses `enter` or `y` to create the sandbox. On the Credentials step, press `a` to choose an optional preferred agent preset; matching stored credentials are highlighted but are not auto-granted.

### Coding agents

Coding agent presets run inside running sandboxes under `beetle-guest supervise` with a PTY, scrollback, `Ctrl+]` detach/reattach, and exit-code capture. Supported presets are `claude` (Claude Code), `codex` (OpenAI Codex), `gemini` (Gemini CLI), `droid` (Factory Droid), and `opencode` (OpenCode); `custom` runs any guest command.

```bash
beetle agent ls
beetle create ~/src/my-repo --name api --profile agent-only \
  --credential work-claude --agent claude
beetle run api --agent claude                    # start and attach interactively
beetle run api --agent claude --detach           # start in the background and print session metadata
beetle run api --agent claude -- --prompt "..."   # pass extra arguments to the preset
beetle run api --agent custom -- my-agent --flag  # run an arbitrary guest command
beetle attach api                                # reattach to the running session
```

`beetle create --agent <name>` validates and saves the sandbox's preferred preset; `beetle run <id>` uses that saved preset when `--agent` is omitted. `beetle run` first runs `beetle-guest preflight` (checking the agent binary on `PATH` and a CA bundle), then starts a detached `beetle-guest supervise --pty` session. Interactive `beetle run` attaches immediately unless `--detach` or `--no-input` is used; `beetle attach <id>` reattaches to a running session and replays scrollback. Press `Ctrl+]` to detach without stopping the agent. When the agent exits, its exit code is recorded and reconciled into `beetle list`, `beetle inspect`, and the TUI; an active session rejects a second `beetle run` with `AGENT_SESSION_ACTIVE`.

Granted credentials matching the preset's providers are routed through the host K1 gateway. Inside the guest, the launch wrapper exports provider `*_BASE_URL` values and `*_API_KEY` values read from `/run/beetle/credentials/session-token`, and generates non-secret config files for `opencode` and `droid` under `/run/beetle/agent-config/`. Raw Keychain secrets never enter the guest, container/exec environment, events, or support bundles. Agent binaries must be present in the sandbox image: build one with `make build-base-image INSTALL_AGENTS=all` (or a subset such as `claude,opencode`), or run a command already in the image with `--agent custom -- <command>`.

### Settings

The Settings overlay and `beetle settings ls|get|set|unset` use the same `settings.yaml` in the config directory. Each row shows its source (`[DEFAULT]`, `[FILE]`, or `[ENV]`) and when a change applies. If the file changes while you edit, the overlay offers to reload instead of overwriting it.

| Key | Default | Applies |
|-----|---------|---------|
| `defaults.profile` | `offline` | New sandboxes |
| `defaults.image` | `beetle-box/base:latest` | New sandboxes |
| `tui.theme` | `auto` (`dark` and `light` also available) | Now |
| `tui.launchMode` | `here` | Now |
| `tui.externalTerminal` | `[]` | Now |
| `tui.refreshSeconds` | `2` (range `1`–`60`) | Now |

`paths.data`, `paths.config`, and `NO_COLOR` are read-only. When `NO_COLOR` is set to a non-empty value, it locks the theme to `none`. To open sandbox shells or agent sessions in another terminal, set `tui.externalTerminal` to an argument list such as `["ghostty","-e"]` before setting `tui.launchMode` to `external`. Beetle Box appends its own executable, `shell` (or `attach` for agents), and the sandbox ID as separate arguments.

### Credentials

Open Settings (`ctrl+s`) and press `g` for Credentials. `n` adds a named credential for any registered provider (`anthropic`, `openai`, `gemini`, or `factory`): choose the provider, then enter the key at the masked terminal prompt. `r` rotates the selected credential's value in the host Keychain without changing its provider or losing any sandbox grants; `d` deletes one after confirmation. The key stays in the host Keychain and isn't shown again, and secrets never enter Bubble Tea messages. You can't delete a credential while a sandbox still has a grant.

From the CLI, `beetle credential set <name> --provider <provider> --stdin` stores a key from stdin (running it again with the same name and provider rotates it), `beetle credential ls` lists metadata, and `beetle credential grant|revoke <sandbox> <name>` manages grants.

In the create wizard, use `space` to choose which stored credentials to grant. `n` can store a credential there too, but doesn't check its grant box. The sandbox gets a gateway session token, not your provider key. For an existing sandbox, `g` opens the grant picker and `R` opens the revoke picker; select a credential and press `y` on the confirmation. Changing grants on a running sandbox restarts its gateway and rotates the guest session token, which can briefly interrupt egress; restart any active agent session afterwards. Rotating a credential value with `r` updates the Keychain value without restarting the gateway, so new requests use the rotated secret.

### CLI

Every dashboard action is also a subcommand (`beetle --help` lists them all):

```bash
beetle create ~/src/my-repo --name api --profile offline   # snapshot a commit into a new sandbox; prints its ID
beetle list                                                # sandboxes and their phase
beetle policy log <id> --decision blocked                  # destinations grouped by host, port and decision
beetle shell <id>                                          # interactive guest shell
beetle diff <id>                                           # review changes on the host
beetle export <id> --dest ./review                         # write reviewed changes to a host directory
beetle stop <id> && beetle resume <id>
beetle remove <id> --force
beetle doctor --json
```

Data and settings live in `$XDG_DATA_HOME/beetle-box` and `$XDG_CONFIG_HOME/beetle-box` (default `~/.local/share` and `~/.config`). Override them with `BEETLE_DATA_DIR` and `BEETLE_CONFIG_DIR`.

### Known limitations

- `beetle-box/base:latest` is built locally from `images/base/Dockerfile` with `make build-base-image`; it is not published. The build requires the Apple `container` CLI and network access for the base packages and any requested agent installers. The default `INSTALL_AGENTS=none` includes no coding agent CLIs, so pass `INSTALL_AGENTS=all` or a comma-separated subset (`claude,codex,gemini,droid,opencode`) to build an image with agents, or pass `--image <image>` to `create`.
- Granting or revoking a credential on a running sandbox restarts its gateway and rotates the guest session token; restart an active agent session (`Ctrl+]`, then `beetle run <id>`) after changing grants so it picks up the new token. Rotating a credential value with `r` does not restart the gateway.
- Networked profiles need `beetle-guest-linux-arm64` next to `beetle` (build it with `make build-guest`), or an executable selected by `BEETLE_GUEST_BIN`; offline sandboxes also attach that helper read-only when available so agents can run offline. If `list` or `inspect` reports `PROXY_DOWN`, `beetle resume <id>` restarts the sandbox VM and its proxy.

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
| `internal/runtime` | Apple `container` lifecycle port (`Runtime`), the `applecli` adapter, and the `runtimetest` in-memory fake |
| `internal/policy` | Allow/deny host/IP/CIDR evaluation contracts with `net/netip` addresses |
| `internal/proxy` | Host Unix-socket proxy controller and credential-injecting upstream route contracts |
| `internal/secrets` | Host-only Keychain port (`Store`), the `keychain` adapter, and the `secretstest` in-memory fake |
| `internal/workspace` | Isolated Git snapshot creation and host-side diff/apply contracts |
| `internal/config` | Profile, approval, and guest hook configuration contracts |
| `internal/app` | Single orchestrator shared by the CLI and the TUI |
| `internal/cli` | Cobra commands; opens the TUI for bare `beetle` on a terminal |
| `internal/tui` | Bubble Tea dashboard; all state and actions go through `internal/app` |

## Project Structure

```
beetle-box/
├── cmd/
│   ├── beetle/                 # Host CLI and TUI entry point
│   └── beetle-guest/           # Static Linux ARM64 guest helper (stdlib-only)
├── internal/
│   ├── app/                    # Application services shared by CLI and TUI
│   ├── cli/                    # Cobra commands and bare-`beetle` TUI launch
│   ├── config/                 # Profile and approval store contracts
│   ├── domain/                 # Core types, SecretValue, domain errors
│   ├── policy/                 # Network policy engine contracts
│   ├── proxy/                  # Host proxy and gateway controller contracts
│   ├── runtime/                # Runtime port, applecli adapter, runtimetest fake
│   ├── secrets/                # Keychain port, keychain adapter, secretstest fake
│   ├── state/                  # State store contracts and bounded RingBuffer
│   ├── tui/                    # Bubble Tea 5-tab dashboard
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

- ✅ **Wave 0**: Go module, core port interfaces, `SecretValue` & `RingBuffer`, in-memory fakes, AST import-boundary tests, and CI
- ✅ **Wave 1**: Apple `container` runtime, `--network none` Unix-socket bridge, and Git snapshot spikes
- ✅ **Wave 2**: Pure core engines (policy evaluation, file-locked state store, config/profile loader, workspace snapshot & host-side diff)
- ✅ **Wave 3**: Host Unix-socket proxy, SSRF dialer, rate limiter, Keychain store, and credential-injecting gateway
- ✅ **Wave 4**: Apple `container` runtime adapter, guest helper, sandbox lifecycle reconciliation, and the offline CLI
- ✅ **Wave 5**: Bubble Tea dashboard with sbx-style cards, keys, profiles, and coding-agent workflow
- ✅ **Wave 6**: Named credential providers (`anthropic`, `openai`, `gemini`, `factory`) with rotation, supervised coding agents (CLI + TUI), reproducible base image, and K1 agent security gates
- 🔲 **Wave 7 (next)**: `.beetlebox.yaml` project proposals, snapshot Dockerfile builds, guest lifecycle hooks, and static remote HTTPS MCP servers
