#!/usr/bin/env bash
# install-ttx.sh — One-line installer for ttx & emx (Tenstorrent bare-metal + ttnn CLI & gateway)
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/LottoLottoLotto/qb2-baremetal/main/install-ttx.sh | sh
set -euo pipefail

REPO="${TTX_RELEASE_REPO:-LottoLottoLotto/qb2-baremetal}"
TAG="${TTX_VERSION:-v0.4.0-ttx-cli}"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

if [[ "$OS" != "linux" || "$ARCH" != "amd64" ]]; then
  echo "Prebuilt bare-metal release currently ships for linux/amd64 (detected ${OS}/${ARCH})." >&2
  echo "Install from source with Go 1.26+: git clone -b ttx-baremetal https://github.com/LottoLottoLotto/endpointmaxxing.git && cd endpointmaxxing && go install ./cmd/emx ./cmd/ttx" >&2
  exit 1
fi

ARCHIVE="ttx-emx-${TAG}-${OS}-${ARCH}.tar.gz"
BASE_URL="${TTX_BASE_URL:-https://github.com/${REPO}/releases/download/${TAG}}"
TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

echo "Downloading ${ARCHIVE} from ${BASE_URL} ..."
curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMPDIR}/${ARCHIVE}"
curl -fsSL "${BASE_URL}/${ARCHIVE}.sha256" -o "${TMPDIR}/${ARCHIVE}.sha256"

if command -v sha256sum >/dev/null 2>&1; then
  (cd "$TMPDIR" && sha256sum -c "${ARCHIVE}.sha256")
elif command -v shasum >/dev/null 2>&1; then
  (cd "$TMPDIR" && shasum -a 256 -c "${ARCHIVE}.sha256")
fi

mkdir -p "$INSTALL_DIR"
tar -xzf "${TMPDIR}/${ARCHIVE}" -C "$TMPDIR"
install -m 0755 "${TMPDIR}/ttx" "${INSTALL_DIR}/ttx"
install -m 0755 "${TMPDIR}/emx" "${INSTALL_DIR}/emx"

echo ""
echo "Installed ttx and emx into ${INSTALL_DIR}"
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *) echo "Add to PATH: export PATH=\"${INSTALL_DIR}:\$PATH\"" ;;
esac

echo ""
"${INSTALL_DIR}/ttx" doctor || true
echo ""
"${INSTALL_DIR}/ttx" list || true
echo ""
echo "Quickstart:"
echo "  ttx run nemochonk-nano-95b                  # pull & serve NemoChonk-95B on QuietBox 2"
echo "  ttx pull <any-org>/<any-tt-bundle>          # pull any 3rd-party baremetal or ttnn HF bundle"
echo "  ttx serve                                   # start unified OpenAI/Anthropic gateway (:7777)"
