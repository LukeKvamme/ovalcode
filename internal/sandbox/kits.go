package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// FeatureSpec defines a trusted, host-owned, pinned opt-in sandbox kit mixin.
type FeatureSpec struct {
	Name        string
	DisplayName string
	Version     string
	Description string
	MarkerPath  string
	MarkerValue string
	Files       map[string]string
}

const (
	goFeatureVersion    = "1.27.0"
	goAMD64SHA256       = "675c26c449cbb18fc24b74650de1eabbae6e16f64326fd85a283fb3b58280685"
	goARM64SHA256       = "51798d2c42d0e1c6ed7fd9f48728b4193abac9e8aad6dbac2fe96a81f5909bda"
	goFeatureMarkerPath = "/usr/local/share/oval-kits/go.marker"

	cToolchainVersion    = "debian-trixie"
	cToolchainMarkerPath = "/usr/local/share/oval-kits/c-toolchain.marker"

	javaFeatureVersion    = "21.0.13.1+2"
	javaReleaseTag        = "jdk-21.0.13.1%2B2"
	javaAMD64Tarball      = "OpenJDK21U-jdk_x64_linux_hotspot_21.0.13.1_2.tar.gz"
	javaAMD64SHA256       = "bb8a93f9ae6e7a693b2b721e85dbeff26ae1a77447985a8d7afcdd9c7cf6222e"
	javaARM64Tarball      = "OpenJDK21U-jdk_aarch64_linux_hotspot_21.0.13.1_2.tar.gz"
	javaARM64SHA256       = "8c72816a6b308842d5ed1f13e5826b69c567da4784f7238d7e800efa71fe54b1"
	javaFeatureMarkerPath = "/usr/local/share/oval-kits/java.marker"

	nodeFeatureVersion    = "22.24.0"
	nodeAMD64SHA256       = "d97f6cf3dcda8aac8401ffc168b0e6b6debb387a10816752e40e4bc88de33fa2"
	nodeARM64SHA256       = "2c80687029b236cb3db838be270e061391b6cee0bf32ac9aa303a3f15c405152"
	nodeFeatureMarkerPath = "/usr/local/share/oval-kits/node.marker"

	rustFeatureVersion    = "1.101.0"
	rustAMD64SHA256       = "1b475e3379079ae73240afe6dac0bef2c2319a8d999cd5a8f7eea708b59168fd"
	rustARM64SHA256       = "d0f91aacd377d8f16d4b8eb6bb22e82bba763ac55764bcce113c94c10704e4f7"
	rustFeatureMarkerPath = "/usr/local/share/oval-kits/rust.marker"

	pythonUVVersion    = "0.14.0"
	pythonUVAMD64SHA   = "5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9"
	pythonUVARM64SHA   = "8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef"
	pythonUVMarkerPath = "/usr/local/share/oval-kits/python-uv.marker"

	godotFeatureVersion    = "4.8-stable"
	godotAMD64SHA256       = "df6cc1aa1dab73ae61bfe9607a4cbcd8e9d8312f1c2792bc7234c2c3bb3b8893"
	godotARM64SHA256       = "0d9b5588338eec74d190e0b48f2c5667a67dbfc6571be2ef1372a1363fdda8eb"
	godotFeatureMarkerPath = "/usr/local/share/oval-kits/godot.marker"

	agentToolsVersion    = "1"
	agentToolsMarkerPath = "/usr/local/share/oval-kits/agent-tools.marker"
	jqVersion            = "jq-1.8.2"
	jqAMD64SHA256        = "b1c22172dd303f3be49e935aa56aa48a8b7a46e0bc838b4997d3bb451495870f"
	jqARM64SHA256        = "8b85c817833814ddca00a144c33705546355afccf0cf39b188f3cdb48b852309"
	yqVersion            = "v4.55.1"
	yqAMD64SHA256        = "6e92be74575f4a03255b0aff9f7fcba37071a26c955387d4f62ca21ed4e190e9"
	yqARM64SHA256        = "69d0349df0e6b6bcedc7261d4672c09169505fbbbce277e4a20dcec8ee7580e9"
	fdVersion            = "v10.5.2"
	fdAMD64SHA256        = "7e2d07fa2b8807642aaec67b7e2972a9fbe4db26fcb340a7372392db42b26694"
	fdARM64SHA256        = "4b144f38bd7352cd4c95020b58e8e575476e60edcdf1dc5e0733e3d01efba6dd"
	astGrepVersion       = "0.51.4"
	astGrepAMD64SHA256   = "d45e3e09868fe7feda84a8d3ea507529c651b5a251e4a39b628a4030180b02e1"
	astGrepARM64SHA256   = "f69f77886e2facaf1ef953566f2dc50cbdc8a6ee0f491d77bbb213443fc7113b"
	shellcheckVersion    = "v0.12.0"
	shellcheckAMD64SHA   = "28827970d4166f58329182a0593f506ea54b40e34f18414ff43392baff9dc754"
	shellcheckARM64SHA   = "ce1d8583a588c1065afc6808ee2d80746d463228323281e625300b3c5df35491"
)

var builtinFeatures = []FeatureSpec{
	{
		Name:        "go",
		DisplayName: "Go " + goFeatureVersion,
		Version:     goFeatureVersion,
		Description: "Pinned Go " + goFeatureVersion + " toolchain (SHA-256 verified, /usr/local/go + /usr/local/bin/go,gofmt)",
		MarkerPath:  goFeatureMarkerPath,
		MarkerValue: "go@" + goFeatureVersion,
		Files: map[string]string{
			"oval-go.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Go ` + goFeatureVersion + `
provides: ["oval-go@` + goFeatureVersion + `.0"]
`,
			"oval-go.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) GO_SHA256="` + goAMD64SHA256 + `" ;; \
      arm64) GO_SHA256="` + goARM64SHA256 + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://go.dev/dl/go` + goFeatureVersion + `.linux-${arch}.tar.gz" -o /tmp/go.tgz; \
    echo "${GO_SHA256}  /tmp/go.tgz" | sha256sum -c -; \
    mkdir -p /out/usr/local /out/usr/local/bin /out/usr/local/share/oval-kits; \
    tar -C /out/usr/local -xzf /tmp/go.tgz; \
    rm -f /tmp/go.tgz; \
    ln -s /usr/local/go/bin/go /out/usr/local/bin/go; \
    ln -s /usr/local/go/bin/gofmt /out/usr/local/bin/gofmt; \
    /out/usr/local/go/bin/go version | grep -q "go` + goFeatureVersion + `"; \
    printf 'go@` + goFeatureVersion + `\n' > /out` + goFeatureMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "c-toolchain",
		DisplayName: "C/C++ (GCC)",
		Version:     cToolchainVersion,
		Description: "GCC, G++, binutils, and libc6-dev for Debian 13 (enables C/C++ builds & go test -race)",
		MarkerPath:  cToolchainMarkerPath,
		MarkerValue: "c-toolchain@" + cToolchainVersion,
		Files: map[string]string{
			"oval-c-toolchain.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval C/C++ Toolchain (Debian Trixie)
provides: ["oval-c-toolchain@13.0.0.0"]
`,
			"oval-c-toolchain.dockerfile": `FROM debian:trixie-slim AS builder
RUN set -eu; \
    mkdir -p /tmp/debs /out/usr/local/share/oval-kits; \
    apt-get update; \
    apt-get install -y --download-only --no-install-recommends \
      -o Dir::Cache::archives=/tmp/debs \
      gcc g++ libc6-dev binutils; \
    for deb in /tmp/debs/*.deb; do \
      dpkg-deb -x "$deb" /out; \
    done; \
    for d in bin sbin lib lib64; do \
      if [ -d "/out/$d" ] && [ ! -L "/out/$d" ]; then \
        mkdir -p "/out/usr/$d"; \
        cp -a "/out/$d/." "/out/usr/$d/"; \
        rm -rf "/out/$d"; \
      fi; \
    done; \
    mkdir -p /out/usr/local/bin; \
    ln -sf /usr/bin/gcc /out/usr/local/bin/cc; \
    ln -sf /usr/bin/g++ /out/usr/local/bin/c++; \
    apt-get install -y --no-install-recommends gcc g++ libc6-dev binutils; \
    gcc --version | head -n 1; \
    g++ --version | head -n 1; \
    printf '#include <stdio.h>\nint main(void){puts("c-ok");return 0;}\n' > /tmp/smoke.c; \
    gcc /tmp/smoke.c -o /tmp/smoke_c && [ "$(/tmp/smoke_c)" = "c-ok" ]; \
    printf '#include <iostream>\nint main(){std::cout<<"cpp-ok\\n";return 0;}\n' > /tmp/smoke.cpp; \
    g++ /tmp/smoke.cpp -o /tmp/smoke_cpp && [ "$(/tmp/smoke_cpp)" = "cpp-ok" ]; \
    rm -rf /tmp/debs /tmp/smoke* /var/lib/apt/lists/*; \
    printf 'c-toolchain@` + cToolchainVersion + `\n' > /out` + cToolchainMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "java",
		DisplayName: "Java 21 LTS",
		Version:     javaFeatureVersion,
		Description: "Pinned Eclipse Temurin OpenJDK 21 LTS (" + javaFeatureVersion + ", SHA-256 verified)",
		MarkerPath:  javaFeatureMarkerPath,
		MarkerValue: "java@" + javaFeatureVersion,
		Files: map[string]string{
			"oval-java.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Java 21 LTS (` + javaFeatureVersion + `)
provides: ["oval-java@21.0.13.1"]
`,
			"oval-java.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) JDK_TAR="` + javaAMD64Tarball + `"; JDK_SHA256="` + javaAMD64SHA256 + `" ;; \
      arm64) JDK_TAR="` + javaARM64Tarball + `"; JDK_SHA256="` + javaARM64SHA256 + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/adoptium/temurin21-binaries/releases/download/` + javaReleaseTag + `/${JDK_TAR}" -o /tmp/jdk.tgz; \
    echo "${JDK_SHA256}  /tmp/jdk.tgz" | sha256sum -c -; \
    mkdir -p /out/usr/local/java /out/usr/local/bin /out/usr/local/share/oval-kits; \
    tar -C /out/usr/local/java --strip-components=1 -xzf /tmp/jdk.tgz; \
    rm -f /tmp/jdk.tgz; \
    for tool in java javac jar javap jshell; do \
      if [ -x "/out/usr/local/java/bin/${tool}" ]; then \
        ln -s "/usr/local/java/bin/${tool}" "/out/usr/local/bin/${tool}"; \
      fi; \
    done; \
    /out/usr/local/java/bin/java -version 2>&1 | grep -q "21\.0\."; \
    /out/usr/local/java/bin/javac -version 2>&1 | grep -q "21\.0\."; \
    printf 'java@` + javaFeatureVersion + `\n' > /out` + javaFeatureMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "node",
		DisplayName: "Node.js 22 LTS",
		Version:     nodeFeatureVersion,
		Description: "Pinned Node.js v" + nodeFeatureVersion + " LTS + npm/npx/corepack (SHA-256 verified)",
		MarkerPath:  nodeFeatureMarkerPath,
		MarkerValue: "node@" + nodeFeatureVersion,
		Files: map[string]string{
			"oval-node.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Node.js ` + nodeFeatureVersion + ` LTS
provides: ["oval-node@` + nodeFeatureVersion + `.0"]
`,
			"oval-node.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl xz-utils && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) NODE_ARCH="x64"; NODE_SHA256="` + nodeAMD64SHA256 + `" ;; \
      arm64) NODE_ARCH="arm64"; NODE_SHA256="` + nodeARM64SHA256 + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://nodejs.org/dist/v` + nodeFeatureVersion + `/node-v` + nodeFeatureVersion + `-linux-${NODE_ARCH}.tar.xz" -o /tmp/node.tar.xz; \
    echo "${NODE_SHA256}  /tmp/node.tar.xz" | sha256sum -c -; \
    mkdir -p /out/usr/local/node /out/usr/local/bin /out/usr/local/share/oval-kits; \
    tar -C /out/usr/local/node --strip-components=1 -xJf /tmp/node.tar.xz; \
    rm -f /tmp/node.tar.xz; \
    for tool in node npm npx corepack; do \
      if [ -e "/out/usr/local/node/bin/${tool}" ]; then \
        ln -s "/usr/local/node/bin/${tool}" "/out/usr/local/bin/${tool}"; \
      fi; \
    done; \
    /out/usr/local/node/bin/node -v | grep -q "v` + nodeFeatureVersion + `"; \
    PATH="/out/usr/local/node/bin:$PATH" /out/usr/local/node/bin/npm -v; \
    printf 'node@` + nodeFeatureVersion + `\n' > /out` + nodeFeatureMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "rust",
		DisplayName: "Rust " + rustFeatureVersion,
		Version:     rustFeatureVersion,
		Description: "Pinned Rust " + rustFeatureVersion + " (rustc/cargo/clippy/rustfmt, SHA-256 verified; pair with c-toolchain for linking)",
		MarkerPath:  rustFeatureMarkerPath,
		MarkerValue: "rust@" + rustFeatureVersion,
		Files: map[string]string{
			"oval-rust.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Rust ` + rustFeatureVersion + `
provides: ["oval-rust@` + rustFeatureVersion + `.0"]
`,
			"oval-rust.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) RUST_TARGET="x86_64-unknown-linux-gnu"; RUST_SHA256="` + rustAMD64SHA256 + `" ;; \
      arm64) RUST_TARGET="aarch64-unknown-linux-gnu"; RUST_SHA256="` + rustARM64SHA256 + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://static.rust-lang.org/dist/rust-` + rustFeatureVersion + `-${RUST_TARGET}.tar.gz" -o /tmp/rust.tgz; \
    echo "${RUST_SHA256}  /tmp/rust.tgz" | sha256sum -c -; \
    mkdir -p /tmp/rust-src /out/usr/local /out/usr/local/share/oval-kits; \
    tar -C /tmp/rust-src --strip-components=1 -xzf /tmp/rust.tgz; \
    rm -f /tmp/rust.tgz; \
    /tmp/rust-src/install.sh --prefix=/out/usr/local --without=rust-docs; \
    rm -rf /tmp/rust-src; \
    LD_LIBRARY_PATH=/out/usr/local/lib /out/usr/local/bin/rustc --version | grep -q "` + rustFeatureVersion + `"; \
    LD_LIBRARY_PATH=/out/usr/local/lib /out/usr/local/bin/cargo --version; \
    printf 'rust@` + rustFeatureVersion + `\n' > /out` + rustFeatureMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "python-uv",
		DisplayName: "Python + uv " + pythonUVVersion,
		Version:     pythonUVVersion,
		Description: "Pinned Astral uv/uvx " + pythonUVVersion + " paired with base python3 (SHA-256 verified)",
		MarkerPath:  pythonUVMarkerPath,
		MarkerValue: "python-uv@" + pythonUVVersion,
		Files: map[string]string{
			"oval-python-uv.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Python + uv ` + pythonUVVersion + `
provides: ["oval-python-uv@` + pythonUVVersion + `.0"]
`,
			"oval-python-uv.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) UV_TARGET="x86_64-unknown-linux-gnu"; UV_SHA256="` + pythonUVAMD64SHA + `" ;; \
      arm64) UV_TARGET="aarch64-unknown-linux-gnu"; UV_SHA256="` + pythonUVARM64SHA + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://github.com/astral-sh/uv/releases/download/` + pythonUVVersion + `/uv-${UV_TARGET}.tar.gz" -o /tmp/uv.tgz; \
    echo "${UV_SHA256}  /tmp/uv.tgz" | sha256sum -c -; \
    mkdir -p /tmp/uv-src /out/usr/local/bin /out/usr/local/share/oval-kits; \
    tar -C /tmp/uv-src --strip-components=1 -xzf /tmp/uv.tgz; \
    install -m 0755 /tmp/uv-src/uv /out/usr/local/bin/uv; \
    install -m 0755 /tmp/uv-src/uvx /out/usr/local/bin/uvx; \
    rm -rf /tmp/uv.tgz /tmp/uv-src; \
    /out/usr/local/bin/uv --version | grep -q "` + pythonUVVersion + `"; \
    printf 'python-uv@` + pythonUVVersion + `\n' > /out` + pythonUVMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "godot",
		DisplayName: "Godot " + godotFeatureVersion,
		Version:     godotFeatureVersion,
		Description: "Pinned Godot " + godotFeatureVersion + " Linux headless binary (SHA-256 verified; export templates separate)",
		MarkerPath:  godotFeatureMarkerPath,
		MarkerValue: "godot@" + godotFeatureVersion,
		Files: map[string]string{
			"oval-godot.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Godot ` + godotFeatureVersion + ` Headless
provides: ["oval-godot@4.8.0.0"]
`,
			"oval-godot.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl unzip && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) GD_ARCH="x86_64"; GD_SHA256="` + godotAMD64SHA256 + `" ;; \
      arm64) GD_ARCH="arm64"; GD_SHA256="` + godotARM64SHA256 + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    GD_ZIP="Godot_v` + godotFeatureVersion + `_linux.${GD_ARCH}.zip"; \
    curl -fsSL "https://github.com/godotengine/godot/releases/download/` + godotFeatureVersion + `/${GD_ZIP}" -o /tmp/godot.zip; \
    echo "${GD_SHA256}  /tmp/godot.zip" | sha256sum -c -; \
    mkdir -p /tmp/godot-src /out/usr/local/bin /out/usr/local/share/oval-kits; \
    unzip -q /tmp/godot.zip -d /tmp/godot-src; \
    install -m 0755 "/tmp/godot-src/Godot_v` + godotFeatureVersion + `_linux.${GD_ARCH}" /out/usr/local/bin/godot; \
    rm -rf /tmp/godot.zip /tmp/godot-src; \
    /out/usr/local/bin/godot --headless --version | grep -q "4\.8\.stable"; \
    printf 'godot@` + godotFeatureVersion + `\n' > /out` + godotFeatureMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
	{
		Name:        "agent-tools",
		DisplayName: "Agent CLI Tools",
		Version:     agentToolsVersion,
		Description: "Pinned jq, yq, fd, ast-grep (sg), and shellcheck for fast agentic search/lint/refactor (SHA-256 verified)",
		MarkerPath:  agentToolsMarkerPath,
		MarkerValue: "agent-tools@" + agentToolsVersion,
		Files: map[string]string{
			"oval-agent-tools.yaml": `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: mixin
displayName: Oval Agent CLI Toolset
provides: ["oval-agent-tools@1.0.0.0"]
`,
			"oval-agent-tools.dockerfile": `FROM debian:trixie-slim AS builder
ARG TARGETARCH
RUN set -eu; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl unzip xz-utils && rm -rf /var/lib/apt/lists/*; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in \
      amd64) \
        JQ_FILE="jq-linux-amd64"; JQ_SHA="` + jqAMD64SHA256 + `"; \
        YQ_FILE="yq_linux_amd64"; YQ_SHA="` + yqAMD64SHA256 + `"; \
        FD_FILE="fd-` + fdVersion + `-x86_64-unknown-linux-musl.tar.gz"; FD_SHA="` + fdAMD64SHA256 + `"; \
        SG_FILE="app-x86_64-unknown-linux-gnu.zip"; SG_SHA="` + astGrepAMD64SHA256 + `"; \
        SC_FILE="shellcheck-` + shellcheckVersion + `.linux.x86_64.tar.xz"; SC_SHA="` + shellcheckAMD64SHA + `" ;; \
      arm64) \
        JQ_FILE="jq-linux-arm64"; JQ_SHA="` + jqARM64SHA256 + `"; \
        YQ_FILE="yq_linux_arm64"; YQ_SHA="` + yqARM64SHA256 + `"; \
        FD_FILE="fd-` + fdVersion + `-aarch64-unknown-linux-gnu.tar.gz"; FD_SHA="` + fdARM64SHA256 + `"; \
        SG_FILE="app-aarch64-unknown-linux-gnu.zip"; SG_SHA="` + astGrepARM64SHA256 + `"; \
        SC_FILE="shellcheck-` + shellcheckVersion + `.linux.aarch64.tar.xz"; SC_SHA="` + shellcheckARM64SHA + `" ;; \
      *) echo "unsupported arch: ${arch}" >&2; exit 1 ;; \
    esac; \
    mkdir -p /tmp/at /out/usr/local/bin /out/usr/local/share/oval-kits; \
    curl -fsSL "https://github.com/jqlang/jq/releases/download/` + jqVersion + `/${JQ_FILE}" -o /tmp/at/jq; \
    echo "${JQ_SHA}  /tmp/at/jq" | sha256sum -c -; \
    install -m 0755 /tmp/at/jq /out/usr/local/bin/jq; \
    curl -fsSL "https://github.com/mikefarah/yq/releases/download/` + yqVersion + `/${YQ_FILE}" -o /tmp/at/yq; \
    echo "${YQ_SHA}  /tmp/at/yq" | sha256sum -c -; \
    install -m 0755 /tmp/at/yq /out/usr/local/bin/yq; \
    curl -fsSL "https://github.com/sharkdp/fd/releases/download/` + fdVersion + `/${FD_FILE}" -o /tmp/at/fd.tgz; \
    echo "${FD_SHA}  /tmp/at/fd.tgz" | sha256sum -c -; \
    mkdir -p /tmp/at/fd && tar -C /tmp/at/fd --strip-components=1 -xzf /tmp/at/fd.tgz; \
    install -m 0755 /tmp/at/fd/fd /out/usr/local/bin/fd; \
    curl -fsSL "https://github.com/ast-grep/ast-grep/releases/download/` + astGrepVersion + `/${SG_FILE}" -o /tmp/at/sg.zip; \
    echo "${SG_SHA}  /tmp/at/sg.zip" | sha256sum -c -; \
    mkdir -p /tmp/at/sg && unzip -q /tmp/at/sg.zip -d /tmp/at/sg; \
    install -m 0755 /tmp/at/sg/ast-grep /out/usr/local/bin/ast-grep; \
    if [ -x /tmp/at/sg/sg ]; then install -m 0755 /tmp/at/sg/sg /out/usr/local/bin/sg; else ln -s /usr/local/bin/ast-grep /out/usr/local/bin/sg; fi; \
    curl -fsSL "https://github.com/koalaman/shellcheck/releases/download/` + shellcheckVersion + `/${SC_FILE}" -o /tmp/at/sc.tar.xz; \
    echo "${SC_SHA}  /tmp/at/sc.tar.xz" | sha256sum -c -; \
    mkdir -p /tmp/at/sc && tar -C /tmp/at/sc --strip-components=1 -xJf /tmp/at/sc.tar.xz; \
    install -m 0755 /tmp/at/sc/shellcheck /out/usr/local/bin/shellcheck; \
    rm -rf /tmp/at; \
    /out/usr/local/bin/jq --version; \
    /out/usr/local/bin/yq --version; \
    /out/usr/local/bin/fd --version; \
    /out/usr/local/bin/ast-grep --version; \
    /out/usr/local/bin/shellcheck --version; \
    printf 'agent-tools@` + agentToolsVersion + `\n' > /out` + agentToolsMarkerPath + `

FROM scratch
COPY --from=builder /out/ /
`,
		},
	},
}

// BuiltinFeatures returns a copy of the registered trusted opt-in kit features.
func BuiltinFeatures() []FeatureSpec {
	out := make([]FeatureSpec, len(builtinFeatures))
	for i, f := range builtinFeatures {
		cp := f
		cp.Files = make(map[string]string, len(f.Files))
		for k, v := range f.Files {
			cp.Files[k] = v
		}
		out[i] = cp
	}
	return out
}

// LookupFeature returns the registered FeatureSpec for name.
func LookupFeature(name string) (FeatureSpec, bool) {
	needle := strings.ToLower(strings.TrimSpace(name))
	for _, f := range builtinFeatures {
		if f.Name == needle {
			return f, true
		}
	}
	return FeatureSpec{}, false
}

// MaterializeFeatures writes the requested built-in feature mixin sources into
// host-owned directories under kitsRoot (e.g. ~/.oval/kits/<name>/), hashes each
// materialized directory deterministically, and returns ordered FeatureSources.
func MaterializeFeatures(kitsRoot string, names []string) ([]FeatureSource, error) {
	if len(names) == 0 {
		return nil, nil
	}
	root := strings.TrimSpace(kitsRoot)
	if root == "" || !filepath.IsAbs(root) {
		return nil, fmt.Errorf("sandbox: kitsRoot %q must be an absolute host-owned path", kitsRoot)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("sandbox: create kits root %q: %w", root, err)
	}

	seen := make(map[string]struct{}, len(names))
	sources := make([]FeatureSource, 0, len(names))
	for _, raw := range names {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}

		spec, ok := LookupFeature(name)
		if !ok {
			known := make([]string, 0, len(builtinFeatures))
			for _, f := range builtinFeatures {
				known = append(known, f.Name)
			}
			return nil, fmt.Errorf("sandbox: unknown kit feature %q (available: %s)", name, strings.Join(known, ", "))
		}

		dir := filepath.Join(root, spec.Name)
		if err := syncFeatureDir(dir, spec.Files); err != nil {
			return nil, fmt.Errorf("sandbox: materialize feature %q: %w", spec.Name, err)
		}
		hash, err := HashFeatureDir(dir)
		if err != nil {
			return nil, fmt.Errorf("sandbox: hash feature %q: %w", spec.Name, err)
		}
		sources = append(sources, FeatureSource{
			Name:        spec.Name,
			Version:     spec.Version,
			SourcePath:  dir,
			ContentHash: hash,
			MarkerPath:  spec.MarkerPath,
			MarkerValue: spec.MarkerValue,
		})
	}
	return sources, nil
}

// syncFeatureDir ensures dir contains exactly the declared files (no stale files or symlinks).
func syncFeatureDir(dir string, files map[string]string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, keep := files[e.Name()]; !keep {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, fname := range names {
		if strings.ContainsAny(fname, `/\`) || fname == "." || fname == ".." {
			return fmt.Errorf("invalid feature filename %q", fname)
		}
		target := filepath.Join(dir, fname)
		// Avoid unnecessary writes when file content already matches.
		if existing, err := os.ReadFile(target); err == nil && string(existing) == files[fname] {
			continue
		}
		if err := os.WriteFile(target, []byte(files[fname]), 0o600); err != nil {
			return err
		}
	}
	return nil
}
