#!/usr/bin/env bash
# Inspect direct Go module dependencies and Go toolchain version for available updates.
#
# Usage:
#   ./scripts/check-deps.sh             Plain terminal table (for `make deps-outdated`)
#   ./scripts/check-deps.sh --markdown  GitHub-flavored Markdown report (for $GITHUB_STEP_SUMMARY)

set -euo pipefail

FORMAT="plain"
if [[ "${1:-}" == "--markdown" || "${1:-}" == "-m" ]]; then
  FORMAT="markdown"
fi

# Capture go list JSON output (network lookup of latest module versions).
MOD_JSON="$(go list -m -u -json all)"
export MOD_JSON

python3 - "$FORMAT" <<'PYEOF'
import json
import os
import sys
import urllib.request
from datetime import datetime, timezone

fmt = sys.argv[1]
raw = os.environ.get("MOD_JSON", "")

dec = json.JSONDecoder()
pos = 0
n = len(raw)
mods = []
while pos < n:
    while pos < n and raw[pos].isspace():
        pos += 1
    if pos >= n:
        break
    obj, pos = dec.raw_decode(raw, pos)
    mods.append(obj)

main_mod = next((m for m in mods if m.get("Main")), {})
direct = [m for m in mods if not m.get("Main") and not m.get("Indirect")]

# Check latest stable Go release from go.dev (best-effort; never fail if offline).
go_current = main_mod.get("GoVersion", "")
go_latest = ""
try:
    req = urllib.request.Request(
        "https://go.dev/dl/?mode=json",
        headers={"User-Agent": "ovalcode-deps-check"},
    )
    with urllib.request.urlopen(req, timeout=8) as resp:
        releases = json.loads(resp.read().decode("utf-8"))
        for r in releases:
            if r.get("stable"):
                go_latest = r.get("version", "").removeprefix("go")
                break
except Exception:
    pass

outdated_count = sum(1 for m in direct if m.get("Update"))
now_utc = datetime.now(timezone.utc).strftime("%Y-%m-%d %H:%M UTC")

if fmt == "markdown":
    print(f"## Direct Go Dependencies (`{now_utc}`)")
    print("")
    if go_current:
        if go_latest and go_latest != go_current:
            print(f"- **Go toolchain (`go.mod`)**: `{go_current}` → latest stable **`{go_latest}`**")
        elif go_latest:
            print(f"- **Go toolchain (`go.mod`)**: `{go_current}` (up to date)")
        else:
            print(f"- **Go toolchain (`go.mod`)**: `{go_current}`")
    print(f"- **Direct modules checked**: {len(direct)} ({outdated_count} with updates available)")
    print("")
    print("| Module | Current | Latest | Status |")
    print("|---|---|---|---|")
    for m in direct:
        path = m.get("Path", "")
        cur = m.get("Version", "")
        upd = m.get("Update")
        if upd:
            latest = upd.get("Version", "")
            status = "Update available"
        else:
            latest = cur
            status = "Up to date"
        print(f"| `{path}` | `{cur}` | `{latest}` | {status} |")
else:
    print(f"ovalcode direct Go dependencies ({now_utc})")
    if go_current:
        if go_latest and go_latest != go_current:
            print(f"  Go toolchain: {go_current} -> {go_latest} (update available)")
        elif go_latest:
            print(f"  Go toolchain: {go_current} (up to date)")
        else:
            print(f"  Go toolchain: {go_current}")
    print("")
    print(f"  {'MODULE':<38} {'CURRENT':<34} {'LATEST':<34} STATUS")
    for m in direct:
        path = m.get("Path", "")
        cur = m.get("Version", "")
        upd = m.get("Update")
        if upd:
            latest = upd.get("Version", "")
            status = "UPDATE"
        else:
            latest = cur
            status = "ok"
        print(f"  {path:<38} {cur:<34} {latest:<34} {status}")
    print("")
    if outdated_count == 0:
        print("All direct dependencies are up to date.")
    else:
        print(f"{outdated_count} direct dependency update(s) available.")
PYEOF
