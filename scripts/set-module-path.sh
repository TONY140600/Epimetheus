#!/usr/bin/env sh
# Usage: scripts/set-module-path.sh github.com/<you>/epimetheus
# Rewrites the Go module path (go.mod + all imports) so `go install .../cmd/epimetheus@latest` works from your repo.
set -eu
[ $# -eq 1 ] || { echo "usage: $0 github.com/<you>/epimetheus" >&2; exit 2; }
OLD="github.com/tony140600/epimetheus"; NEW="$1"
grep -rl --include='*.go' --include='go.mod' --include='*.md' --include='Makefile' "$OLD" . | while read -r f; do
  sed "s#$OLD#$NEW#g" "$f" > "$f.tmp" && mv "$f.tmp" "$f"
done
echo "module path is now $NEW"; go build ./... && echo "build ok"
