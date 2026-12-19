# Sandbox Kits, Pre-Baked Toolchains & Scoped Egress (`ovalcode`)

This document specifies how `ovalcode` provides language toolchains (Go, GCC/C++, Godot 4.8 headless, etc.) inside offline-by-default Docker Sandboxes (`sbx`) microVMs without weakening the `deny-all` runtime network boundary.

> **Status**: Design finalized — ready for implementation alongside Phase 2B/2C (see [`docs/ROADMAP.md`](ROADMAP.md)).

---

## 1. Problem Statement & Real-World Findings

During live dogfooding of `ovalcode` on real workspaces under `sbx policy init deny-all`:
1. **What `sbx/shell` actually ships** (`sbx kit inspect sbx/shell`):
   - `bash`, `git`, `apt`, an isolated in-VM **Docker engine** (with `compose` and `buildx`), `curl`, `gh`, `jq`, `make`, and `python3` (`pip` + `uv`).
   - It does **not** ship `go`, `gcc`/`g++`, `ripgrep` (`rg`), `godot`, `rust`/`cargo`, or `.NET`.
   - *(Note: `podman`/`buildah` are unnecessary because `sbx/shell` already includes a full isolated Docker engine inside the microVM.)*
2. **Why mid-task installation fails (by design)**:
   - Because the microVM runs under `deny-all` outbound egress, DNS and external downloads are blocked at runtime. An agent cannot `apt-get install` or download Go/Godot mid-turn.
3. **Why Direct Mode doesn't provide host binaries**:
   - Direct Mode (and Direct Worktree Mount) mounts your **project files** into the Linux microVM — not your host OS binaries (`/usr/local/go`, Windows/macOS Godot GUI, etc.). To compile, lint, or run tests inside the microVM, the Linux toolchain binary must live inside the sandbox image/kit.

---

## 2. Godot in Direct Mode: Files vs. Headless Binary vs. Export Templates

| Component | What It Is | Needed in Sandbox Kit? |
|---|---|---|
| **Game project files** (`.gd`, `.tscn`, `.tres`, assets) | Mounted into VM via Direct Mode or Direct Worktree (`~/.oval/worktrees/<repo>/<branch>`) | **Already mounted** — agent reads/edits files directly. |
| **Godot 4.8 Headless binary** (`godot --headless`) | Linux Godot engine binary (~60 MB) running without a GUI window | **Yes (Required for Game Dev kit)** — lets the agent validate GDScript syntax/types, load `.tscn` scenes, and run GUT/gdUnit4 tests inside the microVM before handing changes back to your host Godot Editor. |
| **Godot Export Templates** (~800 MB–1.5 GB) | Prebuilt target-platform runtimes (`.exe`, `.x86_64`, `.apk`, `.wasm`) used *only* by `--export-release` | **No (Opt-in only)** — in Direct Mode you playtest and export directly on your host Godot Editor. Keep out of the default `oval-godot` kit to stay lean and fast. |

---

## 3. Three-Layer Local Kit Architecture

Custom images/kits are **built on the host** (where normal internet access works) and loaded locally into `sbx` (`sbx kit` local directory / `sbx template load`) — **no Docker Hub push and no private registry mirror required**. At runtime, microVMs stay strictly `deny-all`.

```text
docker.io/sbx/shell (upstream base: bash, git, apt, docker+compose+buildx, python3+uv, make, jq, gh)
  │
  └──► kits/oval-base/
         + build-essential (gcc, g++, libc6-dev)
         + ripgrep (rg — dramatically accelerates ovalcode's `grep` tool)
         + fd-find, unzip, ca-certificates, pkg-config
         ✓ Build-time smoke test: gcc --version && rg --version && git --version && python3 --version
         │
         ├──► kits/oval-go/
         │      + Go 1.27.x (pinned tarball + SHA256 verification, GOPATH/GOMODCACHE configured)
         │      + Optional: golangci-lint / delve
         │      ✓ Build-time smoke test: go version && go env && CGO_ENABLED=1 go test (tiny test)
         │
         └──► kits/oval-godot/
                + Godot 4.8-stable Linux x86_64/arm64 binary (`godot` on PATH)
                + Minimal headless shared libs (libfontconfig1, libgl1, libxi6, libxcursor1, libxinerama1, libxrandr2, libasound2t64/libasound2)
                + Export templates EXCLUDED by default (optional build arg `INSTALL_EXPORT_TEMPLATES=1`)
                ✓ Build-time smoke test: godot --headless --version
```

### Build-Time Smoke Testing Invariant
Every kit Dockerfile / build script **MUST** end with explicit verification `RUN` checks (`--version` + minimal execution check) so missing shared libraries, broken download URLs, or bad `PATH` exports fail **immediately at image build time**, never mid-agent-session.

---

## 4. Project-Specific Dependencies & Configuration

### 4.1 Per-Project Kit Selection (Already Supported!)
`internal/config` already honors `sandbox.kit` from `<workspace>/.oval/settings.json` safely:

```json
{
  "sandbox": {
    "mode": "direct",
    "kit": "oval-godot"
  }
}
```

Future enhancement: support composable `sandbox.kits` (`[]string`) mapping directly to repeated `dockersbx.WithSpecKit(...)` calls in `internal/sandbox/sdk.go` so a project can layer mixins cleanly (e.g., `["oval-base", "oval-go", "oval-godot"]`) or point to a local project kit directory (`"./.oval/kit"`).

*(Trust boundary note: Verify before allowing arbitrary repo-local `kit` build scripts that untrusted repos cannot execute arbitrary host commands during kit build; kit builds must ALWAYS require explicit user initiation like `oval kit build`, never silent execution on `oval` startup!)*

### 4.2 Handling Recursive Dependencies (`go get`, `uv add`, `npm install`, `cargo`)
Keep runtime egress `deny-all` by default. When a project legitimately needs to pull new third-party dependencies:

1. **Preferred — Scoped Per-Sandbox Registry Allowlist (NEVER `allow-all`)**:
   - `sbx v0.57.0` supports per-sandbox hostname allow rules while blocking everything else (including your entire home LAN!):
     ```bash
     sbx policy allow network --sandbox <sandbox-name> proxy.golang.org
     sbx policy allow network --sandbox <sandbox-name> sum.golang.org
     # Or for Python / Node:
     sbx policy allow network --sandbox <sandbox-name> pypi.org
     sbx policy allow network --sandbox <sandbox-name> files.pythonhosted.org
     ```
   - Combined with `sandbox.lifecycle: "persist"`, once Go/Python/npm caches are warm inside the persistent microVM, you can remove the allow rule (`sbx policy rm network ...`) and return to 100% offline operation.
2. **One-Off Static Assets / Godot Plugins**:
   - In Direct Mode / Direct Worktree, simply download/unpack plugins into the project directory on the host — they appear inside the microVM instantly.

---

## 5. Planned CLI & Implementation Steps

1. Add `kits/` directory (`kits/oval-base/`, `kits/oval-go/`, `kits/oval-godot/`) with pinned versions, SHA256 checks, and build-time smoke tests.
2. Verify exact local loading flow with `sbx v0.57.0` + `github.com/docker/sandbox-sdk/go` (`sbx template load` vs local `sbx kit` directory vs `WithSpecKit`).
3. Add `oval kit ls` / `oval kit build <base|go|godot>` helpers (and optional `/settings` kit selector) so building and updating toolchains is one command.
4. Expose optional scoped registry presets in `ovalcode` (`sandbox.network.allow_hosts` wired into per-sandbox `sbx policy allow network`) while keeping `deny_all` as the ironclad default and never allowing repo `.oval/settings.json` to widen `allow_hosts`.
