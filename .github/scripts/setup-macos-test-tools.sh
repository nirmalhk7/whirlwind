#!/usr/bin/env bash
set -euo pipefail

archive="$RUNNER_TEMP/nono.tar.gz"
curl --fail --silent --show-error --location --retry 3 \
  https://github.com/nolabs-ai/nono/releases/download/v0.81.0/nono-v0.81.0-aarch64-apple-darwin.tar.gz \
  --output "$archive"
echo "728b1deefbf6390c9b74fc982efbded1e1c4b37b99dcdefa2e07266dfef4d9e9  $archive" | shasum -a 256 -c
bin="$RUNNER_TEMP/test-tools"
mkdir -p "$bin"
tar -xzf "$archive" -C "$bin" nono
"$bin/nono" --version
archive="$RUNNER_TEMP/qlty.tar.xz"
curl --fail --silent --show-error --location --retry 3 \
  https://github.com/qltysh/qlty/releases/download/v0.668.0/qlty-aarch64-apple-darwin.tar.xz \
  --output "$archive"
echo "ed936ec361a0b5ba13483cddf2252864b77005cb7cca979adc956b22b2bbad42  $archive" | shasum -a 256 -c
tar -xJf "$archive" -C "$bin" --strip-components 1 qlty-aarch64-apple-darwin/qlty
"$bin/qlty" --version
echo "$bin" >> "$GITHUB_PATH"

provision="$RUNNER_TEMP/qlty-provision"
mkdir -p "$provision/home" "$provision/repository/.qlty"
git -C "$provision/repository" init --quiet --template=
cat > "$provision/repository/.qlty/qlty.toml" <<'EOF'
config_version = "0"
[[source]]
name = "default"
default = true
[[plugin]]
name = "gitleaks"
version = "8.29.1"
EOF
(
  cd "$provision/repository"
  env -i PATH="$bin:$PATH" HOME="$provision/home" CI=true qlty install --no-progress --filter gitleaks
)
scanner="$provision/home/.qlty/cache/tools/gitleaks/8.29.1-cc562a26256f/gitleaks"
echo "6b4a0d6f46c72e3154f22223fcae893a72ae6ac951ea2d5736c5d7b001df9029  $scanner" | shasum -a 256 -c
echo "WHIRLWIND_TEST_QLTY_TOOLS=$provision/home/.qlty/cache/tools" >> "$GITHUB_ENV"
