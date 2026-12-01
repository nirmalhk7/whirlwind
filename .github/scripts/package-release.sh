#!/usr/bin/env bash
set -euo pipefail

target=${1:?Set the release target}
output=${2:?Set the archive output directory}
case "$target" in
  linux-amd64|darwin-arm64) ;;
  *) printf 'Unsupported release target: %s\n' "$target" >&2; exit 1 ;;
esac
actual="$(go env GOOS)-$(go env GOARCH)"
if [[ "$actual" != "$target" ]]; then
  printf 'Go target %s does not match archive target %s\n' "$actual" "$target" >&2
  exit 1
fi

mkdir -p "$output"
stage=$(mktemp -d "$output/.whirlwind-package.XXXXXX")
trap 'rm -rf "$stage"' EXIT
bundle="whirlwind-$target"
root="$stage/$bundle"
mkdir -p "$root/bin" "$root/scripts"
go build -mod=readonly -trimpath -o "$root/" \
  ./cmd/whirlwind ./cmd/whirlwind-dashboard ./cmd/whirlwind-verify ./cmd/whirlwind-onboard
for command in whirlwind whirlwind-dashboard whirlwind-verify whirlwind-onboard; do
  test -x "$root/$command"
done
printf '%s\n' "$target" > "$root/WHIRLWIND_RELEASE"
install -m 755 bin/whirlwind "$root/bin/whirlwind"
for script in scripts/whirlwind-cli.mjs scripts/coding-efficiency.mjs \
  scripts/local-supervisor.mjs scripts/launcher-*.mjs; do
  [[ $script == *.test.mjs ]] || cp "$script" "$root/scripts/"
done
for bridge in claude nono openshell sandbox; do
  mkdir -p "$root/bridges/$bridge"
  for file in "bridges/$bridge/"*.mjs "bridges/$bridge/"*.json; do
    if [[ -f $file && $file != *.test.mjs ]]; then
      cp "$file" "$root/bridges/$bridge/"
    fi
  done
done

tar -czf "$stage/$bundle.tar.gz" -C "$stage" "$bundle"
tar -tzf "$stage/$bundle.tar.gz"
mv "$stage/$bundle.tar.gz" "$output/"
