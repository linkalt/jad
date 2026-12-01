#!/usr/bin/env bash
# Release build for a VPS deployment: the frontend bundle (frontend_new/dist) and the backend
# binary (backend-go ./cmd/jad). Both are built by default, so a deploy never ships a stale
# frontend_new/dist next to a new binary.
#
# Usage: scripts/build-release.sh [--dry-run] [--frontend-only | --backend-only]
#                                 [--backend-out PATH] [-h | --help]
#
#   --dry-run          print the steps and run none of them (frontend_new/ and backend-go/ stay untouched)
#   --frontend-only    build only frontend_new/dist
#   --backend-only     build only the backend binary
#   --backend-out PATH write the binary to PATH (default: ./jad in backend-go/, the plain `go build ./cmd/jad` result)
#
# Frontend steps (in frontend_new/): remove dist, `npm run build` (theme:build, tsc -b, vite build),
# then `astryx doctor --built dist`, the delivery gate of frontend_new/CLAUDE.md; a failing
# doctor fails the release. Backend step (in backend-go/): `go build ./cmd/jad`.
#
# Not for coding-agent or executor sessions: they never run `npm run build` (they use `npm test`
# and `npm run typecheck`), so they never run this script outside --dry-run. Operators and CI run it
# when they release or deploy. `npm run build` rewrites the tracked src/themes/neutral/theme.css.
set -euo pipefail

usage() {
  sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
}

die() {
  printf 'build-release.sh: %s\n' "$1" >&2
  exit 2
}

dry_run=0
frontend=1
backend=1
only=""
backend_out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1 ;;
    --frontend-only) only="${only:+$only+}frontend"; backend=0 ;;
    --backend-only) only="${only:+$only+}backend"; frontend=0 ;;
    --backend-out)
      [ $# -ge 2 ] || die "--backend-out needs a path"
      [ -n "$2" ] || die "--backend-out needs a non-empty path"
      backend_out=$2
      shift
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
  shift
done
case "$only" in
  *+*) die "--frontend-only and --backend-only cannot be combined" ;;
esac
if [ "$frontend" -eq 0 ] && [ "$backend" -eq 0 ]; then
  die "nothing to build"
fi
if [ -n "$backend_out" ] && [ "$backend" -eq 0 ]; then
  die "--backend-out needs the backend build (not --frontend-only)"
fi

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)

# A relative --backend-out is relative to where the operator ran the script, not to backend-go/.
if [ -n "$backend_out" ]; then
  case "$backend_out" in
    /*) ;;
    *) backend_out="$PWD/$backend_out" ;;
  esac
fi

# step DIR COMMAND... : print the step, and run it in DIR unless --dry-run.
step() {
  local dir=$1
  shift
  printf '+ (cd %q &&' "$dir"
  printf ' %q' "$@"
  printf ')\n'
  if [ "$dry_run" -eq 0 ]; then
    (cd "$dir" && "$@")
  fi
}

if [ "$frontend" -eq 1 ]; then
  step "$root/frontend_new" rm -rf dist
  step "$root/frontend_new" npm run build
  step "$root/frontend_new" npx --no-install astryx doctor --built dist
fi
if [ "$backend" -eq 1 ]; then
  if [ -n "$backend_out" ]; then
    step "$root/backend-go" go build -o "$backend_out" ./cmd/jad
  else
    step "$root/backend-go" go build ./cmd/jad
  fi
fi
if [ "$dry_run" -eq 1 ]; then
  echo "dry run: nothing was run"
fi
