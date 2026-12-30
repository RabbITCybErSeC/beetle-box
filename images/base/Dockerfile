# Reproducible Beetle Box base image (linux/arm64).
#
# Build with:
#   make build-base-image
# or directly:
#   container build --arch arm64 -t beetle-box/base:latest \
#     --build-arg INSTALL_AGENTS=none -f images/base/Dockerfile images/base
#
# INSTALL_AGENTS accepts:
#   none, all, or a comma-separated subset of claude,codex,gemini,droid,opencode
#
# No COPY instructions are used: no host dotfiles, SSH keys, .env files, or
# credentials can enter the image. Agent CLIs are installed from their upstream
# npm packages or installers into a temporary HOME that is removed afterwards.
FROM node:22-bookworm-slim

ENV DEBIAN_FRONTEND=noninteractive \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    NPM_CONFIG_FUND=false

# Optional coding agent CLIs to bake into the image.
ARG INSTALL_AGENTS=none

# Guest preflight requires a non-empty CA bundle; coding agents require Node.js
# (already provided by the base image), git, curl, bash, tar, jq, and ripgrep.
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        bash \
        ca-certificates \
        curl \
        git \
        jq \
        ripgrep \
        tar; \
    rm -rf /var/lib/apt/lists/*; \
    test -s /etc/ssl/certs/ca-certificates.crt; \
    test -x /bin/sh; \
    node --version; \
    npm --version

SHELL ["/bin/bash", "-c"]

# Install the requested coding agent CLIs. Each agent is installed explicitly
# from its upstream npm package or official installer; unsupported values fail
# the build with a clear error instead of silently producing an incomplete image.
RUN set -euo pipefail; \
    requested="$(printf '%s' "${INSTALL_AGENTS:-none}" | tr -d '[:space:]')"; \
    if [[ "$requested" == "none" ]]; then \
        echo "No coding agents requested (INSTALL_AGENTS=none)."; \
        exit 0; \
    fi; \
    if [[ "$requested" == "all" ]]; then \
        requested="claude,codex,gemini,droid,opencode"; \
    fi; \
    install_claude() { \
        npm install --global --no-audit --no-fund @anthropic-ai/claude-code; \
        command -v claude >/dev/null; \
    }; \
    install_codex() { \
        npm install --global --no-audit --no-fund @openai/codex; \
        command -v codex >/dev/null; \
    }; \
    install_gemini() { \
        npm install --global --no-audit --no-fund @google/gemini-cli; \
        command -v gemini >/dev/null; \
    }; \
    install_droid() { \
        local tmp_home; \
        tmp_home="$(mktemp -d)"; \
        curl -fsSL https://app.factory.ai/cli | HOME="$tmp_home" SHELL=/bin/bash sh; \
        install -m 0755 "$tmp_home/.local/bin/droid" /usr/local/bin/droid; \
        rm -rf "$tmp_home"; \
        command -v droid >/dev/null; \
    }; \
    install_opencode() { \
        local tmp_home; \
        tmp_home="$(mktemp -d)"; \
        curl -fsSL https://opencode.ai/install | HOME="$tmp_home" SHELL=/bin/bash bash -s -- --no-modify-path; \
        install -m 0755 "$tmp_home/.opencode/bin/opencode" /usr/local/bin/opencode; \
        rm -rf "$tmp_home"; \
        command -v opencode >/dev/null; \
    }; \
    IFS=',' read -ra entries <<< "$requested"; \
    for agent in "${entries[@]}"; do \
        case "$agent" in \
            "") \
                echo "Empty entry in INSTALL_AGENTS='${INSTALL_AGENTS}'." >&2; \
                exit 1; \
                ;; \
            none) \
                echo "INSTALL_AGENTS=none cannot be combined with other agents." >&2; \
                exit 1; \
                ;; \
            all) \
                echo "INSTALL_AGENTS=all must be used alone." >&2; \
                exit 1; \
                ;; \
            claude) install_claude ;; \
            codex) install_codex ;; \
            gemini) install_gemini ;; \
            droid) install_droid ;; \
            opencode) install_opencode ;; \
            *) \
                echo "Unsupported INSTALL_AGENTS entry '${agent}'. Expected none, all, or a comma-separated subset of claude, codex, gemini, droid, opencode." >&2; \
                exit 1; \
                ;; \
        esac; \
    done; \
    npm cache clean --force >/dev/null 2>&1 || true; \
    rm -rf /root/.npm /root/.cache

WORKDIR /workspace

CMD ["/bin/bash"]
