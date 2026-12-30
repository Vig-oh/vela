#!/usr/bin/env bash
# Installs the latest prebuilt Vela CLI binary into ~/.local/bin (override with VELA_INSTALL_DIR).
# Note: `vela run/check/fmt/test/repl/lsp` need zero extra tools; `vela build` needs GCC.
set -euo pipefail

REPO="${VELA_REPO:-Vig-oh/vela}"
INSTALL_DIR="${VELA_INSTALL_DIR:-$HOME/.local/bin}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$OS" in
  linux)  OS="linux" ;;
  darwin) OS="darwin" ;;
  *)
    echo "Unsupported OS: $OS (build from source with 'go build ./cmd/vela')" >&2
    exit 1
    ;;
esac

case "$ARCH" in
  x86_64|amd64)  ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    echo "Unsupported architecture: $ARCH (build from source with 'go build ./cmd/vela')" >&2
    exit 1
    ;;
esac

ARCHIVE="vela-${OS}-${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/latest/download"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/vela_install.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

echo "Downloading ${ARCHIVE} from ${REPO}..."
curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMP}/${ARCHIVE}"
curl -fsSL "${BASE_URL}/SHA256SUMS.txt" -o "${TMP}/SHA256SUMS.txt"

EXPECTED="$(grep "  ${ARCHIVE}\$" "${TMP}/SHA256SUMS.txt" | awk '{print $1}')"
if [[ -z "$EXPECTED" ]]; then
  echo "Checksum entry for ${ARCHIVE} not found in SHA256SUMS.txt" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "${TMP}/${ARCHIVE}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "${TMP}/${ARCHIVE}" | awk '{print $1}')"
else
  echo "Neither sha256sum nor shasum found; aborting unverified install." >&2
  exit 1
fi

if [[ "$EXPECTED" != "$ACTUAL" ]]; then
  echo "SHA-256 mismatch for ${ARCHIVE}!" >&2
  echo "  expected: $EXPECTED" >&2
  echo "  actual:   $ACTUAL" >&2
  exit 1
fi

tar -C "$TMP" -xzf "${TMP}/${ARCHIVE}"
mkdir -p "$INSTALL_DIR"
install -m 755 "${TMP}/vela" "${INSTALL_DIR}/vela"

echo "Installed Vela to ${INSTALL_DIR}/vela"
case ":$PATH:" in
  *":${INSTALL_DIR}:"*) ;;
  *) echo "Add to PATH: export PATH=\"${INSTALL_DIR}:\$PATH\"" ;;
esac
echo "Verify with: vela version"
