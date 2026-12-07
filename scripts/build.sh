#!/usr/bin/env bash
# Build sub2proxy locally or across all release targets (windows/linux/darwin x amd64/arm64).
# Usage:
#   ./scripts/build.sh                    # local host build -> ./dist/sub2proxy
#   ./scripts/build.sh --release          # multi-platform release builds
#   VERSION=0.2.0 ./scripts/build.sh --release
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
OUTPUT_DIR="${OUTPUT_DIR:-${REPO_ROOT}/dist}"
TAGS="with_quic,with_utls,with_wireguard,with_gvisor,with_clash_api"

RELEASE=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --release)
      RELEASE=1
      shift
      ;;
    --output|-o)
      OUTPUT_DIR="$2"
      shift 2
      ;;
    --version|-v)
      VERSION="$2"
      shift 2
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 1
      ;;
  esac
done

if [[ -z "${VERSION:-}" ]]; then
  if git -C "${REPO_ROOT}" describe --tags --always --dirty >/dev/null 2>&1; then
    VERSION="$(git -C "${REPO_ROOT}" describe --tags --always --dirty)"
  else
    VERSION="0.1.0"
  fi
fi

COMMIT="dev"
if git -C "${REPO_ROOT}" rev-parse --short HEAD >/dev/null 2>&1; then
  COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short HEAD)"
fi

BUILD_DATE="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
SINGBOX_VERSION="$(awk '/github\.com\/sagernet\/sing-box / {print $2; exit}' "${REPO_ROOT}/go.mod" | sed 's/^v//')"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}"
if [[ -n "${SINGBOX_VERSION}" ]]; then
  LDFLAGS="${LDFLAGS} -X github.com/sagernet/sing-box/constant.Version=${SINGBOX_VERSION}"
fi

mkdir -p "${OUTPUT_DIR}"

build_target() {
  local goos="$1"
  local goarch="$2"
  local out_file="$3"
  echo "Building ${goos}/${goarch} -> ${out_file}"
  (
    cd "${REPO_ROOT}"
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${goarch}" \
      go build -trimpath -tags "${TAGS}" -ldflags "${LDFLAGS}" -o "${out_file}" ./cmd/sub2proxy
  )
}

if [[ "${RELEASE}" -eq 1 ]]; then
  TARGETS=(
    "windows amd64 .exe"
    "windows arm64 .exe"
    "linux amd64 "
    "linux arm64 "
    "darwin amd64 "
    "darwin arm64 "
  )
  for spec in "${TARGETS[@]}"; do
    read -r goos goarch ext <<< "${spec}"
    build_target "${goos}" "${goarch}" "${OUTPUT_DIR}/sub2proxy-${VERSION}-${goos}-${goarch}${ext}"
  done
  echo "Release build complete in ${OUTPUT_DIR}"
else
  HOST_OS="$(go env GOOS)"
  HOST_ARCH="$(go env GOARCH)"
  EXT=""
  if [[ "${HOST_OS}" == "windows" ]]; then
    EXT=".exe"
  fi
  build_target "${HOST_OS}" "${HOST_ARCH}" "${OUTPUT_DIR}/sub2proxy${EXT}"
  echo "Local build complete: ${OUTPUT_DIR}/sub2proxy${EXT}"
fi
