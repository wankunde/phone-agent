#!/usr/bin/env bash
set -euo pipefail

repository="${PHONE_AGENT_REPO:-wankunde/phone-agent}"
version="${PHONE_AGENT_VERSION:-latest}"
install_dir="${PHONE_AGENT_INSTALL_DIR:-$HOME/.local/bin}"
data_dir="${PHONE_AGENT_DATA_DIR:-$HOME/.local/share/phone-agent}"

fail() {
  printf 'phone-agent installer: %s\n' "$1" >&2
  exit 1
}

case "$(uname -s)" in
  Darwin) operating_system="darwin" ;;
  Linux) operating_system="linux" ;;
  *) fail "unsupported operating system: $(uname -s)" ;;
esac

case "$(uname -m)" in
  arm64 | aarch64) architecture="arm64" ;;
  x86_64 | amd64) architecture="amd64" ;;
  *) fail "unsupported CPU architecture: $(uname -m)" ;;
esac

asset="phone-agent-${operating_system}-${architecture}"
if [[ "$version" == "latest" ]]; then
  release_base="https://github.com/${repository}/releases/latest/download"
else
  release_base="https://github.com/${repository}/releases/download/${version}"
fi

command -v curl >/dev/null 2>&1 || fail "curl is required"

download_dir="$(mktemp -d)"
trap 'rm -rf "$download_dir"' EXIT

printf 'Downloading %s...\n' "$asset"
curl --fail --location --retry 3 --output "${download_dir}/${asset}" \
  "${release_base}/${asset}"
curl --fail --location --retry 3 --output "${download_dir}/SHA256SUMS" \
  "${release_base}/SHA256SUMS"

expected="$(awk -v name="$asset" '$2 == name { print $1; exit }' \
  "${download_dir}/SHA256SUMS")"
[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || fail "checksum entry not found for ${asset}"

if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "${download_dir}/${asset}" | awk '{ print $1 }')"
else
  actual="$(shasum -a 256 "${download_dir}/${asset}" | awk '{ print $1 }')"
fi
[[ "$actual" == "$expected" ]] || fail "SHA-256 verification failed for ${asset}"

mkdir -p "$install_dir"
staged="${install_dir}/.phone-agent.$$"
install -m 0755 "${download_dir}/${asset}" "$staged"
mv -f "$staged" "${install_dir}/phone-agent"
binary="${install_dir}/phone-agent"

printf 'Installed %s\n' "$binary"

if [[ "$#" -eq 0 ]]; then
  mkdir -p "$data_dir"
  printf 'Starting trusted-LAN Runtime in %s\n' "$data_dir"
  exec "$binary" serve --dev-lan --data-dir "$data_dir"
fi

exec "$binary" "$@"
