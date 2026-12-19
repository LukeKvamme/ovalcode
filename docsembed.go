package ovalcode

import "embed"

// EmbeddedDocs bundles the project's canonical documentation directly into the oval binary
// so ~/.oval/documentation/ is kept automatically in sync whenever ovalcode is built/installed.
//
//go:embed README.md AGENTS.md docs/*.md
var EmbeddedDocs embed.FS
