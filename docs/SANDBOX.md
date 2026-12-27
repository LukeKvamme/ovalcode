# OS-Native Sandboxing (`ovalcode`)

`ovalcode` isolates agent file and shell tools (`bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep`) using lightweight, zero-daemon **OS-native process sandboxes** (kernel namespaces on Linux/WSL2 and Seatbelt MAC profiles on macOS — **not** hardware-virtualized microVMs), with an explicit opt-in `--no-sandbox` fallback:

| Platform | Default Backend (`backend: "auto"`) | Mechanism | Startup |
|---|---|---|---|
| **Linux / WSL2** | `bwrap` (Bubblewrap) | Unprivileged Linux mount, PID, IPC, UTS, and network namespaces | ~5 ms |
| **macOS** | `seatbelt` (`/usr/bin/sandbox-exec`) | macOS kernel MAC Seatbelt (SBPL) deny-by-default profile | ~5 ms |
| **Any OS (opt-in)** | `none` (`--no-sandbox`) | Direct host execution (clearly flagged `⚠ UNSANDBOXED`) | 0 ms |

No background daemon, no hypervisor/VM disk images, no container runtime, and zero leftover state on exit.

---

## 1. Security Model & Isolation Boundaries

### 1.1 Linux / WSL2 (`internal/sandbox/bwrap.go`)
Every command runs inside an allowlist-constructed mount namespace (`bwrap`) with `--die-with-parent`, `--new-session`, and `--clearenv`:

- **Read-Write (ONLY two places):**
  1. The active workspace directory (and its subfolders): `--bind <workspace> <workspace>`
  2. A private per-session temporary directory (`0700`, removed on `Stop()`/`Shutdown()`) bound to `/tmp`, hosting ephemeral `HOME=/tmp/home`, `GOCACHE=/tmp/go-build`, `XDG_CACHE_HOME=/tmp/cache`, and `TMPDIR=/tmp`.
- **Read-Only (allowlisted):**
  - Core system trees (`/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`, `/lib32`, `/opt`, `/etc`), faithfully preserving merged-`/usr` symlinks.
  - Auto-detected safe host toolchain & cache paths if present (`go env GOROOT` / `GOMODCACHE`, `~/go/bin`, `~/.local/bin`, `~/.local/lib`, `~/.local/share/{uv,mise,fnm,pyenv}`, `~/.cargo`, `~/.rustup`, `~/.nvm`, `~/.pyenv`, `~/.rbenv`, `~/.volta`, `~/.bun`, `~/.deno`, `~/.sdkman`, `~/.asdf`, `~/.nix-profile`, `~/.cache/{uv,pip}`, `~/.npm`).
  - Any extra trusted read-only host paths configured in global `~/.oval/settings.json` (`sandbox.ro_paths`).
- **Completely nonexistent inside the sandbox:**
  - `~/.oval` (API keys, sessions, global settings)
  - `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `~/.docker`, `~/.netrc`, `~/.git-credentials`
  - `/mnt/c` (Windows C: drive on WSL2)
  - Sibling repositories in `~/code/*` or anywhere else in `$HOME`
- **Network isolation:**
  - `deny_all` (default): passes `--unshare-net`, giving the command its own loopback-only network namespace (blocks internet, LAN, AND host `127.0.0.1` services).
  - `allow_all`: omits `--unshare-net` and binds the resolved `/etc/resolv.conf` target read-only (including `/mnt/wsl/resolv.conf` on WSL2 and `/run/systemd/resolve/...` on systemd-resolved) so `go get`, `npm install`, and `uv sync` work cleanly.
- **Sanitized environment (`--clearenv`):**
  - Only an explicit non-secret allowlist (`PATH`, `HOME`, `TMPDIR`, `GOCACHE`, `GOROOT`, `GOPATH`, `GOMODCACHE`, `TERM`, `LANG`, `USER`, etc.) is passed into the sandbox. Host API keys (`OPENROUTER_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, etc.) never enter the sandboxed process environment.
  - Windows `/mnt/*` paths and unmounted host paths are stripped from `PATH`.

### 1.2 macOS (`internal/sandbox/seatbelt.go`)
Every command runs under `/usr/bin/sandbox-exec -p <generated-sbpl>`:

- Starts with `(version 1)` and `(deny default)`.
- Allows minimal process/dyld/IPC primitives (`process-exec`, `process-fork`, `signal`, `sysctl-read`, `mach-lookup`, `ipc-posix-shm*`, `file-ioctl`) and directory metadata traversal (`file-read-metadata`) on ancestor directories so `getcwd`/`stat`/`realpath` work without exposing directory contents.
- Allows **read-only** access to macOS system/toolchain trees (`/System`, `/usr`, `/bin`, `/sbin`, `/Library`, `/opt`, `/Applications`, `/etc`, `/private/etc`, `/private/var/db`, `/dev`) plus allowlisted RO toolchain/cache paths and global `sandbox.ro_paths`.
- **Explicitly denies** `~/.oval`, `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `~/.docker`, `~/.netrc`, and `~/.git-credentials` **before** allowing workspace read-write access. Because Seatbelt applies last-matching-rule-wins semantics, a managed Git worktree at `~/.oval/worktrees/<repo>/<branch>` remains readable/writable while `~/.oval/settings.json`, `~/.oval/agents.json`, and `~/.oval/sessions/` stay blocked.
- Allows **read-write ONLY** inside `<workspace>` (+ symlink-resolved realpath) and the private per-session temp directory (+ realpath).
- Network is denied by default (`deny_all`); `(allow network-outbound network-inbound system-socket)` is emitted only when `allow_all` is configured.
- Uses the exact same secret-free environment allowlist as `bwrap`.

### 1.3 Opt-In Unsandboxed Mode (`--no-sandbox` / `backend: "none"`)
When explicitly requested via `oval --no-sandbox` or trusted global `~/.oval/settings.json` (`"sandbox": {"backend": "none"}`):

- Commands execute directly on the host in `<workspace>` without filesystem or network isolation.
- Standard LLM API key env vars (`ANTHROPIC_API_KEY`, `OPENROUTER_API_KEY`, `OPENAI_API_KEY`) are still stripped from tool subprocess environments to prevent accidental leaks into transcripts.
- The TUI displays a prominent `⚠ UNSANDBOXED` header badge and emits a startup warning.

---

## 2. Configuration & Trust Boundary

Configure in **trusted global `~/.oval/settings.json`**:

```json
{
  "sandbox": {
    "backend": "auto",
    "ro_paths": ["/opt/godot", "~/my-custom-sdk"],
    "network": {
      "default_policy": "deny_all"
    }
  }
}
```

### Global vs. Repo Trust Boundary
`<repo>/.oval/settings.json` is treated as **untrusted input** (it may come from a cloned repository). `internal/config` strictly **ignores** repo attempts to set:
- `sandbox.backend` (a repo can never disable your sandbox via `"backend": "none"`)
- `sandbox.ro_paths` (a repo can never mount `~/.ssh` or `~/.oval` into the sandbox)
- `sandbox.network` (a repo can never enable outbound network access)

### Controlling Network Access
- **Default**: `deny_all` (offline — host Go module caches and host toolchains work offline read-only).
- **One-session CLI override**: `oval --sandbox-net` (sets `allow_all` for that launch without editing `settings.json`).
- **Live TUI toggle (persisted globally)**:
  - `/sandbox net online` / `/sandbox net offline`
  - `/settings` → **Sandbox network** row (applies immediately in ~1 ms and saves to `~/.oval/settings.json`).
- **Host-side downloads**: Because host toolchain caches (like `~/go/pkg/mod`) are mounted read-only, you can also run `go mod download` in a normal host shell and the sandbox sees the downloaded modules immediately while remaining 100% offline.

---

## 3. Prerequisites & Diagnostics

- **Linux / WSL2**: Requires `bubblewrap` (`bwrap`):
  ```bash
  sudo apt-get update && sudo apt-get install -y bubblewrap   # Debian/Ubuntu/WSL2
  sudo dnf install -y bubblewrap                              # Fedora/RHEL
  sudo pacman -S bubblewrap                                   # Arch Linux
  ```
- **macOS**: Uses built-in `/usr/bin/sandbox-exec` (zero dependencies to install).
- Verify anytime with `oval doctor` or `oval setup --sandbox`.
