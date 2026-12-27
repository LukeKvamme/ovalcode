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
