package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// List returns the daemon's sandbox inventory, including host workspace paths
// when available. The SDK version used by ovalcode does not expose those paths
// in SandboxInfo, so the local CLI's machine-readable inventory is used.
// Custom socket paths are rejected rather than risking inventory from a
// different daemon than the one used by this provider.
func (p *SDKProvider) List(ctx context.Context) ([]SandboxDescriptor, error) {
	if strings.TrimSpace(p.socketPath) != "" {
		return nil, errors.New("sandbox inventory is unavailable for a custom socket path")
	}
	sbxPath, err := exec.LookPath("sbx")
	if err != nil {
		return nil, errors.New("sbx CLI not found on PATH")
	}
	listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(listCtx, sbxPath, "--no-input", "ls", "--format", "json")
	out, err := cmd.Output()
	if err != nil {
		// Do not echo raw daemon stderr into the TUI or logs; it can contain
		// environment-specific or sensitive diagnostic details.
		if listCtx.Err() != nil {
			return nil, fmt.Errorf("sbx ls --format json: %w", listCtx.Err())
		}
		return nil, fmt.Errorf("sbx ls --format json: %w", err)
	}
	return parseSandboxInventory(out)
}

func parseSandboxInventory(out []byte) ([]SandboxDescriptor, error) {
	var rows []struct {
		ID         string   `json:"id"`
		Name       string   `json:"name"`
		Status     string   `json:"status"`
		Workspaces []string `json:"workspaces"`
		Mounts     []string `json:"mounts"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("decode sbx ls JSON: %w", err)
	}
	result := make([]SandboxDescriptor, 0, len(rows))
	for _, row := range rows {
		d := SandboxDescriptor{ID: row.ID, DisplayName: row.Name, Status: row.Status}
		for _, workspace := range row.Workspaces {
			d.WorkspaceDirs = appendWorkspacePath(d.WorkspaceDirs, workspace)
		}
		for _, mount := range row.Mounts {
			d.WorkspaceDirs = appendWorkspacePath(d.WorkspaceDirs, mountHostPath(mount))
		}
		result = append(result, d)
	}
	return result, nil
}

func appendWorkspacePath(paths []string, candidate string) []string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return paths
	}
	for _, existing := range paths {
		if existing == candidate {
			return paths
		}
	}
	return append(paths, candidate)
}

// mountHostPath extracts the host side of sbx's HOST:CONTAINER mount display
// while preserving Windows drive letters and ignoring container options.
func mountHostPath(mount string) string {
	// HOST:CONTAINER is displayed with an absolute container path. The
	// first ":/" is therefore the separator, and any :ro/:rw suffix is
	// ignored. Fall back to the last colon for relative container paths.
	idx := strings.Index(mount, ":/")
	if idx <= 0 {
		idx = strings.LastIndex(mount, ":")
	}
	if idx <= 0 || idx == len(mount)-1 {
		return ""
	}
	return strings.TrimSpace(mount[:idx])
}

// StopByID stops one explicitly identified sandbox without discovering or
// starting any other workload.
func (p *SDKProvider) StopByID(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("sandbox ID is required")
	}
	box, err := p.client.Sandboxes.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("get sandbox %q for stop: %w", id, err)
	}
	if err := box.Stop(ctx); err != nil {
		return fmt.Errorf("stop sandbox %q: %w", id, err)
	}
	return nil
}
