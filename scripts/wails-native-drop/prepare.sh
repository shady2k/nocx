#!/usr/bin/env bash
# Prepare a pinned Wails source copy and print its Go workspace path.
set -euo pipefail

root=$(cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$root"
module=github.com/wailsapp/wails/v3
version=$(GOWORK=off go list -m -f '{{.Version}}' "$module")
if [[ "$version" != v3.0.0-beta.9 ]]; then
  printf 'The native file drop patch needs to be reviewed against Wails %s.\n' "$version" >&2
  exit 1
fi

patch="$root/scripts/wails-native-drop/wails-beta9.patch"
key=$(git hash-object "$patch")
cache="$root/build/wails-native"
reference="$cache/$key.path"
if [[ ! -f "$reference" ]]; then
  mkdir -p "$cache"
  staging=$(mktemp -d "$cache/.prepare.XXXXXX")
  trap 'rm -rf -- "$staging"' EXIT
  GOWORK=off go mod download "$module@$version"
  source=$(go env GOMODCACHE)/$module@$version
  cp -R -- "$source" "$staging/wails"
  chmod -R u+w "$staging/wails"
  (cd "$staging/wails" && GIT_CEILING_DIRECTORIES="$staging" git apply --whitespace=nowarn "$patch")
  go_version=$(GOWORK=off go list -m -f '{{.GoVersion}}')
  printf 'go %s\n' "$go_version" > "$staging/go.work"
  GOWORK=off go work edit -use=../../.. -replace="$module=./wails" "$staging/go.work"
  # Publish only a fully prepared workspace. Concurrent callers can use
  # the first complete copy, and a failed preparation leaves no reference.
  printf '%s\n' "${staging##*/}" > "$staging/path"
  if ln "$staging/path" "$reference"; then
    trap - EXIT
  elif [[ ! -f "$reference" ]]; then
    printf 'Could not publish the prepared Wails workspace.\n' >&2
    exit 1
  fi
fi

read -r prepared < "$reference"
printf '%s\n' "$cache/$prepared/go.work"
