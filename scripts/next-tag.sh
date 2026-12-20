#!/usr/bin/env bash
# Compute or create the next Go-safe CalVer release tag: v<MAJOR>.<YYYYMM>.<N>
# Default MAJOR=0 (e.g. v0.202612.0 -> v0.202612.1 -> v0.202701.0).
# Graduate to v1.YYYYMM.N anytime via: MAJOR=1 ./scripts/next-tag.sh --create
#
# Usage:
#   ./scripts/next-tag.sh [--preview]   Print the next tag (no git changes)
#   ./scripts/next-tag.sh --create      Verify clean tree + vet/test, create annotated tag

set -euo pipefail

MODE="preview"
MAJOR="${MAJOR:-0}"
MESSAGE=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --preview|-p)
      MODE="preview"
      shift
      ;;
    --create|-c)
      MODE="create"
      shift
      ;;
    --major)
      MAJOR="$2"
      shift 2
      ;;
    -m|--message)
      MESSAGE="$2"
      shift 2
      ;;
    -h|--help)
      sed -n '2,10p' "$0"
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 2
      ;;
  esac
done

if ! [[ "$MAJOR" =~ ^[01]$ ]]; then
  echo "Error: MAJOR must be 0 or 1 for Go module compatibility without a /vN suffix (got '$MAJOR')." >&2
  exit 2
fi

YYYYMM="$(date -u +%Y%m)"
PREFIX="v${MAJOR}.${YYYYMM}."

MAX_N=-1
while IFS= read -r tag; do
  [[ -z "$tag" ]] && continue
  suffix="${tag#"$PREFIX"}"
  if [[ "$suffix" =~ ^[0-9]+$ ]]; then
    if (( suffix > MAX_N )); then
      MAX_N="$suffix"
    fi
  fi
done < <(git tag -l "${PREFIX}*")

NEXT_N=$(( MAX_N + 1 ))
NEXT_TAG="${PREFIX}${NEXT_N}"

if [[ "$MODE" == "preview" ]]; then
  echo "$NEXT_TAG"
  exit 0
fi

# --create mode: enforce clean working tree and passing tests before tagging.
if [[ -n "$(git status --porcelain)" ]]; then
  echo "Error: working tree is not clean. Commit or stash changes before tagging." >&2
  git status -sb >&2
  exit 1
fi

echo "Running verification (make vet && make test) before tagging ${NEXT_TAG}..."
make vet
make test

if [[ -z "$MESSAGE" ]]; then
  MESSAGE="Release ${NEXT_TAG}"
fi

git tag -a "$NEXT_TAG" -m "$MESSAGE"
echo ""
echo "✓ Created annotated tag: ${NEXT_TAG}"
echo "  Push to trigger GitHub Release:"
echo "    git push origin ${NEXT_TAG}"
