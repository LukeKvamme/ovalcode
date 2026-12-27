# Sandbox Kits, Opt-In Toolchains & Scoped Egress (`ovalcode`)

This document specifies how `ovalcode` will provide opt-in language toolchains inside offline-by-default Docker Sandboxes (`sbx`) microVMs without weakening the runtime network boundary or allowing an untrusted repository to select executable provisioning content.

> **Status**: Trust boundary, provisioning manifests, hybrid CLI creation adapter, scoped policy reconciliation, `/settings` + `oval setup` feature toggles, `/sandbox warm` + per-call `sandbox_warm` tool, and 8 pinned opt-in mixins (**Go 1.27.0**, **C/C++ GCC**, **Java 21 LTS**, **Node.js 22 LTS**, **Rust 1.101.0**, **Python + uv 0.14.0**, **Godot 4.8-stable headless**, and **Agent CLI Tools** `jq`/`yq`/`fd`/`ast-grep`/`shellcheck` — all live-verified on `sbx v0.57.0`) are implemented. See [`docs/ROADMAP.md`](ROADMAP.md).

---

## 1. Product Direction

Use the existing `sbx/shell` workload as the minimal trusted base. It supplies standard shell and project tooling; do not install a compiler or language runtime into every sandbox by default.

Users explicitly opt in to features such as:

| Feature | Initial scope | Important limit |
|---|---|---|
| Go | Pinned Go toolchain for the repository | Go race tests also need a C toolchain; downloaded modules are not automatically cached. |
| C/C++ | Compiler, linker, and only required build utilities | Keep separate from Go so users can select only what they need. |
| Godot | Pinned headless Linux binary and required shared libraries | Export templates remain separate and opt-in. |
| Node | Runtime and package manager | Dependency caches require separate provisioning. |
| JVM | JDK and explicitly selected build tools | Large; do not include by default. |
| Rust | Pinned Rust toolchain | Registry caches require separate provisioning. |

The first production vertical slice should contain **one** feature, not every profile. Go plus only the C/archive prerequisites required by this repository's race tests is a candidate, but its exact package set must be measured against the pinned base image.

Feature selection belongs in trusted host-owned configuration and explicit setup/settings workflows. Changing features requires explicit sandbox recreation because an existing persistent sandbox is reused before new creation options could apply.

---

## 2. Trust Boundary

`<workspace>/.oval/settings.json` is untrusted input.

- `sandbox.kit` is **global-only**. `internal/config.mergeRepoSettings` ignores repository values and emits a `config_trust` warning.
- `oval init --project` does not write `sandbox.kit` into starter repository settings.
- Repository settings must not select local kit paths, Git sources, OCI references, startup commands, credentials, environment, policies, or host mounts.
- Kit source builds and sandbox recreation require explicit user initiation. Normal startup must not silently build repository-supplied content.
- `sandbox.network`, `sandbox.socket_path`, and `tools.host_allowlist` remain global-only.
- Automatic secret binding remains disabled. Credentials and inference stay on the host.
- Runtime egress remains deny-all unless the user explicitly approves a narrow exception.

This is a preventive trust boundary. The earlier repository-kit behavior was a risk requiring review, not a demonstrated host-compromise exploit.

---

## 3. Verified SBX Mechanism

Host probes used `sbx v0.57.0` and `github.com/docker/sandbox-sdk/go` at `v0.0.0-20261218185311-f9ea517be02f`. The reusable scripts are under `scripts/`; their results are investigation evidence, not production test coverage.

### 3.1 Source Form Versus Packaged Artifacts

The successful probe used a **Buildx source-form kit** containing:

```text
oval-kit-probe.yaml
oval-kit-probe.dockerfile
marker.txt
```

Its YAML began with:

```yaml
# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
```

This is different from the `spec.yaml` plus optional `files/` layout expected by `sbx kit pack` and `sbx kit push`. Do not conflate the two formats. A hand-written packaged `spec.yaml` artifact has not been validated.

### 3.2 Probe Results

| Path | Observed result |
|---|---|
| Buildx schema-v3 frontend | Passed with `sandbox-kit 3.0.0-m.14 (7c8b7cd5)`. |
| CLI build of local source and CLI create with `sbx/shell` | Passed; marker file verified inside the microVM. |
| Direct SDK create with `WithSpecKit("sbx/shell")` | Passed. |
| Direct SDK create with an absolute local source path | Failed: HTTP 400 invalid OCI reference. |
| Direct SDK create with an unqualified builder-produced `sbx-kit-src:` tag | Failed: HTTP 502 `KIT_RESOLUTION_FAILED`; daemon log showed a Docker Hub fetch receiving 401. |
| Direct SDK create with the fully qualified local template name | Also failed: HTTP 502 `KIT_RESOLUTION_FAILED`. |
| SDK attach to CLI-created kit sandbox | Passed: attach, start, marker exec, and stop. |
| Hybrid disposable lifecycle | Passed: CLI create with local mixin and read-write workspace; SDK attach/exec/stop/start/exec/delete; both markers survived SDK-driven sandbox stop/start. |
| Two local source mixins | Passed: both built through the CLI; SDK attach/exec/stop/start/delete worked; both mixin markers and the workspace marker survived SDK-driven sandbox stop/start. |
| Scoped network policy lifecycle | Passed: exact allow-rule ID persisted through SDK-driven sandbox stop/start; exact-ID revocation succeeded; absence persisted through a second cycle; default deny remained; disposable resources were cleaned up. |

The CLI mounted the local source read-only into `sbx-kit-builder`, streamed build content, and created through legacy `POST /sandbox` with a resolved composition. The SDK's `WithSpecKit` only appends the supplied reference; direct `POST /v0/sandboxes` creation did not reproduce the CLI's local-source build/resolve orchestration.

A local entry in `sbx template ls` therefore does **not** establish that direct SDK kit creation can resolve that reference.

**Terminology limit:** `box.Stop(ctx)` and `box.Start(ctx)` are SDK-driven **sandbox** stop/start operations. They do not restart `sandboxd` or any SDK service. Persistence across a daemon/service restart remains unverified.

### 3.3 Leading Implementation Seam

The leading design is a narrow host-side creation adapter:

```text
trusted global feature selection
  → explicit user-initiated creation using approved local mixin sources
  → sbx CLI create with workload, workspace, resources, and network options
  → Go SDK attach for normal Engine operations
```

The successful hybrid probe establishes basic Direct Mode interoperability. It does not establish production readiness.

Registry publication is not required by the proven hybrid path. Do not add a registry dependency unless a later supported design requires it.

---

## 4. Required Production Contract

Before enabling custom features in ovalcode, define and test all of the following:

1. **Trusted source resolution**
   - Map stable feature names to exact host-owned source directories and content versions.
   - Reject repository-relative paths, symlinks that escape approved roots, unexpected fields, credentials, and unapproved mounts/policies.
   - Never parse a repository's `.oval/` content as provisioning instructions.

2. **Explicit creation and recreation**
   - Show the workload, feature sources, workspace, resources, and network effects before creation.
   - Require user initiation for builds and for deleting/recreating a persistent sandbox.
   - Never silently delete an existing sandbox after a creation or verification failure.

3. **SDK attach and workspace identity**
   - Attach by the exact ovalcode display name.
   - Verify the expected workspace path and read/write behavior.
   - Preserve `DirectStrategy` behavior and keep frontend/core decoupling.

4. **Network reconciliation**
   - Use sandbox-scoped CLI rules (`sbx policy allow/rm network --sandbox NAME ...`) for the hybrid path; local `sbx policy attach` does not exist.
   - Inspect structured rules with `sbx policy ls --json` or `--wide`; revoke only exact ovalcode-owned rule IDs after revalidating scope. Host probes confirmed add → strict JSON inspection → remove by ID → default deny preserved, and exact-ID persistence/revocation across SDK-driven sandbox stop/start. Persistence across `sandboxd`/service restart remains untested.
   - The tested daemon omits `policy_ids` from `sandbox.create.inputs` and reports `networkpolicy.get` unserved. Do not assume SDK creation-time policy attachment or SDK policy inspection works locally.
   - `SDKInstance.NetworkPolicy` returns an unverified empty summary on inspection failure and `sandbox.ResolveNetworkMode` renders `<configured> (configured; unverified)` so configured policy is never mistaken for observed enforcement.
   - Verify deny-all and scoped `allow_hosts` configuration on CLI-created sandboxes after attach and SDK-driven sandbox stop/start. Never let a repo widen egress. Data-plane enforcement and daemon/service-restart persistence require separate explicit tests.

5. **Lifecycle and failure cleanup**
   - Test persistent reuse, explicit reset/recreate, ephemeral deletion, stop/restart, and workspace switching.
   - Clean up only resources created by the current operation.
   - Preserve the existing sandbox and diagnostics when creation or verification fails.

6. **CLI compatibility**
   - Treat `sbx` as an external versioned boundary.
   - Prefer structured output where supported; do not scrape human-readable progress text for security decisions.
   - Capture bounded stdout/stderr without exposing secrets and return actionable errors.

7. **Multiple features**
   - Test repeated `--kit` behavior and non-secret kit arguments with trusted disposable fixtures.
   - Do not expose a composable configuration schema until that path passes end-to-end tests.

---

## 5. Toolchain Build Invariants

Every production feature source must:

- Pin tool versions and verify download SHA256 hashes.
- Use the actual pinned base-image inventory; do not copy package lists from an older guest.
- End with build-time smoke tests for every enabled component.
- Test execution inside the created microVM, not only successful image construction.
- Test offline behavior after provisioning.
- Avoid automatic secret binding and unapproved network policy changes.
- Rebuild or refresh warmed dependency caches when dependency manifests change.

A compiler alone does not provide offline builds. Go modules, npm packages, Cargo crates, JVM artifacts, and Python packages need explicit cache or vendor strategies. Godot export templates remain separate from the headless validation tool.

---

## 6. Dependency Downloads and Egress

Scoped `sandbox.network.allow_hosts` already exists in global configuration and is passed into the current SDK creation path. Repository network settings are ignored.

Permanent per-language registry allowlists have supply-chain and exfiltration costs, especially in Direct Mode where the real workspace can contain untracked secrets. A possible future `oval sandbox warm` flow would:

1. Apply a curated, narrow set of host rules with explicit approval.
2. Download required dependencies inside a persistent sandbox.
3. Remove the rules and restore deny-all.
4. Report what was cached.

That flow is a proposal, not an implementation. Prefer one-off host-mediated approval or host-side download/cache provisioning until its UX and security contract are defined.

---

## 7. Implementation Order

1. **Done and host-validated:** ignore repo `sandbox.kit`, warn, and stop writing it from `InitProject`. Focused config tests, `gofmt`, `make vet`, and the full race-enabled `make test` passed.
2. **Validation complete:** the targeted wrapping and selection tests passed; coordinate mapping passed for pre-wrapped content and intentionally skipped the over-wide case with a recorded mismatch. Keep any TUI fix separate from the kit work.
3. Specify and test the hybrid creation/reset/network contract with disposable fixtures.
4. Implement the smallest trusted creation adapter with explicit approval and failure cleanup.
5. Add one pinned opt-in toolchain feature with build-time and offline smoke tests.
6. Add setup/`/settings` selection only after recreation semantics are reliable.
7. Add further languages only when needed; avoid baking all of them into every sandbox.
