package version

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// Build-time variables optionally stamped via -ldflags:
//
//	-X github.com/LukeKvamme/ovalcode/internal/version.Version=v0.202701.0
//	-X github.com/LukeKvamme/ovalcode/internal/version.Commit=<sha>
//	-X github.com/LukeKvamme/ovalcode/internal/version.BuildDate=<rfc3339>
//	-X github.com/LukeKvamme/ovalcode/internal/version.Dirty=true|false
//
// When built via plain `go build` or `go install ...@<tag>`, missing fields are
// populated automatically from Go's embedded runtime/debug.BuildInfo.
var (
	Version   = "dev"
	Commit    = ""
	BuildDate = ""
	Dirty     = ""
)

// Tested minimum host runtime dependency versions checked by `oval doctor`.
// Mismatches surface as warnings rather than hard errors so newer/patched builds stay usable.
const (
	TestedMinSBX = "0.57.0"
	TestedMinGit = "2.38.0" // required for `git merge-tree --write-tree`
)

// DirectDepPaths lists ovalcode's direct Go module dependencies in display order.
// Versions are read at runtime from debug.ReadBuildInfo() so they never drift from go.mod.
var DirectDepPaths = []string{
	"github.com/docker/sandbox-sdk/go",
	"charm.land/bubbletea/v2",
	"charm.land/bubbles/v2",
	"charm.land/lipgloss/v2",
}

// DepInfo represents a compiled-in Go module dependency from debug.ReadBuildInfo.
type DepInfo struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Replace string `json:"replace,omitempty"`
}

// ToolInfo captures a detected external host CLI tool (e.g. sbx, git).
type ToolInfo struct {
	Name       string `json:"name"`
	Path       string `json:"path,omitempty"`
	Version    string `json:"version,omitempty"`
	RawOutput  string `json:"raw_output,omitempty"`
	MinVersion string `json:"min_version,omitempty"`
	MeetsMin   bool   `json:"meets_min"`
	Error      string `json:"error,omitempty"`
}

// Info aggregates ovalcode build metadata and compiled-in Go dependencies.
type Info struct {
	Version     string     `json:"version"`
	Commit      string     `json:"commit,omitempty"`
	ShortCommit string     `json:"short_commit,omitempty"`
	BuildDate   string     `json:"build_date,omitempty"`
	Dirty       bool       `json:"dirty,omitempty"`
	GoVersion   string     `json:"go_version"`
	OS          string     `json:"os"`
	Arch        string     `json:"arch"`
	DirectDeps  []DepInfo  `json:"direct_deps,omitempty"`
	AllDeps     []DepInfo  `json:"all_deps,omitempty"`
	HostTools   []ToolInfo `json:"host_tools,omitempty"`
}

// Current collects build metadata from ldflags and runtime/debug.ReadBuildInfo.
func Current() Info {
	info := Info{
		Version:   strings.TrimSpace(Version),
		Commit:    strings.TrimSpace(Commit),
		BuildDate: strings.TrimSpace(BuildDate),
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
	if strings.EqualFold(strings.TrimSpace(Dirty), "true") || strings.TrimSpace(Dirty) == "1" {
		info.Dirty = true
	}

	bi, ok := debug.ReadBuildInfo()
	if ok && bi != nil {
		if bi.GoVersion != "" {
			info.GoVersion = bi.GoVersion
		}
		// When installed via `go install github.com/LukeKvamme/ovalcode/cmd/oval@v0.YYYYMM.N`,
		// Go populates bi.Main.Version with the release tag automatically even without Makefile ldflags.
		// Ignore Go's synthetic untagged pseudo-versions ("(devel)" / "v0.0.0-...") so local
		// untagged builds format cleanly as "dev-<shortsha>".
		if (info.Version == "" || info.Version == "dev") &&
			bi.Main.Version != "" &&
			bi.Main.Version != "(devel)" &&
			!strings.HasPrefix(bi.Main.Version, "v0.0.0-") {
			info.Version = bi.Main.Version
		}
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if info.Commit == "" {
					info.Commit = s.Value
				}
			case "vcs.time":
				if info.BuildDate == "" {
					info.BuildDate = s.Value
				}
			case "vcs.modified":
				if strings.TrimSpace(Dirty) == "" && strings.EqualFold(s.Value, "true") {
					info.Dirty = true
				}
			}
		}

		depMap := make(map[string]DepInfo, len(bi.Deps))
		all := make([]DepInfo, 0, len(bi.Deps))
		for _, d := range bi.Deps {
			if d == nil {
				continue
			}
			item := DepInfo{
				Path:    d.Path,
				Version: d.Version,
			}
			if d.Replace != nil {
				item.Replace = d.Replace.Path
				if d.Replace.Version != "" {
					item.Replace += "@" + d.Replace.Version
				}
			}
			depMap[d.Path] = item
			all = append(all, item)
		}
		info.AllDeps = all

		direct := make([]DepInfo, 0, len(DirectDepPaths))
		for _, p := range DirectDepPaths {
			if d, found := depMap[p]; found {
				direct = append(direct, d)
			}
		}
		info.DirectDeps = direct
	}

	if info.Version == "" {
		info.Version = "dev"
	}
	if len(info.Commit) > 7 {
		info.ShortCommit = info.Commit[:7]
	} else {
		info.ShortCommit = info.Commit
	}
	return info
}

// Short returns the concise version token (e.g. "v0.202612.0", "dev-d0a1f12", or "dev").
func Short() string {
	info := Current()
	if info.Version != "dev" {
		if info.Dirty && !strings.HasSuffix(info.Version, "-dirty") && !strings.HasSuffix(info.Version, "+dirty") {
			return info.Version + "-dirty"
		}
		return info.Version
	}
	if info.ShortCommit != "" {
		v := "dev-" + info.ShortCommit
		if info.Dirty {
			v += "-dirty"
		}
		return v
	}
	return "dev"
}

// OneLine returns a compact, script-friendly single-line version string.
func OneLine() string {
	info := Current()
	ver := Short()
	meta := make([]string, 0, 3)
	if info.ShortCommit != "" && !strings.Contains(ver, info.ShortCommit) {
		c := info.ShortCommit
		if info.Dirty && !strings.HasSuffix(ver, "-dirty") {
			c += "-dirty"
		}
		meta = append(meta, c)
	}
	meta = append(meta, info.GoVersion, info.OS+"/"+info.Arch)
	return fmt.Sprintf("ovalcode %s (%s)", ver, strings.Join(meta, ", "))
}

// UserAgent returns the HTTP User-Agent header value for outbound requests.
func UserAgent() string {
	return "ovalcode/" + Short()
}

// SandboxSDKVersion returns the compiled-in version of github.com/docker/sandbox-sdk/go.
func SandboxSDKVersion() string {
	info := Current()
	for _, d := range info.DirectDeps {
		if d.Path == "github.com/docker/sandbox-sdk/go" {
			return d.Version
		}
	}
	return ""
}

// DetectHostTools probes the host's live `git` and `sbx` binaries and checks them
// against TestedMinGit and TestedMinSBX.
func DetectHostTools(ctx context.Context) []ToolInfo {
	return []ToolInfo{
		DetectTool(ctx, "git", []string{"--version"}, TestedMinGit),
		DetectTool(ctx, "sbx", []string{"--version"}, TestedMinSBX),
	}
}

// DetectTool resolves a CLI binary on PATH, executes its version flag with a short timeout,
// parses its SemVer, and evaluates it against minVersion (if non-empty).
func DetectTool(ctx context.Context, name string, args []string, minVersion string) ToolInfo {
	res := ToolInfo{
		Name:       name,
		MinVersion: minVersion,
	}
	path, err := exec.LookPath(name)
	if err != nil {
		res.Error = "not found in PATH"
		return res
	}
	res.Path = path

	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, path, args...).CombinedOutput()
	raw := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(raw, '\n'); idx >= 0 {
		raw = strings.TrimSpace(raw[:idx])
	}
	res.RawOutput = raw
	if err != nil {
		res.Error = fmt.Sprintf("version check failed: %v", err)
		return res
	}

	if ver, ok := ParseSemver(raw); ok {
		res.Version = ver
		if minVersion != "" {
			res.MeetsMin = CompareSemver(ver, minVersion) >= 0
		} else {
			res.MeetsMin = true
		}
	}
	return res
}

var semverRe = regexp.MustCompile(`v?(\d+)\.(\d+)(?:\.(\d+))?`)

// ParseSemver extracts the first MAJOR.MINOR[.PATCH] version triple from command output
// (e.g. "sbx version v0.57.0 ..." -> "0.57.0", "git version 2.47.1.windows.1" -> "2.47.1").
func ParseSemver(raw string) (string, bool) {
	m := semverRe.FindStringSubmatch(raw)
	if len(m) < 3 {
		return "", false
	}
	patch := "0"
	if m[3] != "" {
		patch = m[3]
	}
	return fmt.Sprintf("%s.%s.%s", m[1], m[2], patch), true
}

// CompareSemver compares two MAJOR.MINOR.PATCH version strings (ignoring optional leading 'v').
// Returns -1 if a < b, 0 if a == b, and +1 if a > b.
func CompareSemver(a, b string) int {
	pa := parseTriple(a)
	pb := parseTriple(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

func parseTriple(s string) [3]int {
	ver, ok := ParseSemver(s)
	if !ok {
		return [3]int{}
	}
	parts := strings.Split(ver, ".")
	var out [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out
}
