#!/usr/bin/env bash
# launch.sh — Foreground trampoline for emx's builtin tt-bundle engine.
# Prefers `ttx exec-bundle` or `emx tt exec-bundle` (Go manifest/security validator + syscall.Exec),
# falling back directly to `<bundle>/run.sh` for standard tt-model-manager v6 bundles.
set -euo pipefail

BUNDLE_DIR="${1:?bundle directory required}"
shift

if [[ -n "${EMX_SELF:-}" && -x "${EMX_SELF}" ]]; then
  exec "${EMX_SELF}" tt exec-bundle "${BUNDLE_DIR}" "$@"
fi
if command -v ttx >/dev/null 2>&1; then
  exec ttx exec-bundle "${BUNDLE_DIR}" "$@"
fi
if command -v emx >/dev/null 2>&1; then
  exec emx tt exec-bundle "${BUNDLE_DIR}" "$@"
fi

# Minimal fallback when neither ttx nor emx is on PATH: execute standard v6 run.sh directly.
HOST="127.0.0.1"
PORT="8000"
NAME=""
EXTRA=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --host) HOST="$2"; shift 2 ;;
    --port) PORT="$2"; shift 2 ;;
    --name) NAME="$2"; shift 2 ;;
    --cache|--profile|--weights) shift 2 ;;
    --) shift; EXTRA+=("$@"); break ;;
    *) EXTRA+=("$1"); shift ;;
  esac
done

if [[ -x "${BUNDLE_DIR}/install.sh" && ! -f "${BUNDLE_DIR}/.ttx-installed" && ! -d "${BUNDLE_DIR}/.venv" ]]; then
  (cd "${BUNDLE_DIR}" && bash ./install.sh)
  touch "${BUNDLE_DIR}/.ttx-installed" || true
fi

if [[ -f "${BUNDLE_DIR}/run.sh" ]]; then
  cd "${BUNDLE_DIR}"
  ARGS=(--host "${HOST}" --port "${PORT}")
  if [[ -n "${NAME}" ]]; then
    ARGS+=(--served-model-name "${NAME}")
  fi
  exec bash ./run.sh "${ARGS[@]}" "${EXTRA[@]}"
fi

echo "tt-bundle launch error: neither ttx/emx nor ${BUNDLE_DIR}/run.sh found" >&2
exit 1
