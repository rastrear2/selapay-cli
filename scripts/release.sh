#!/usr/bin/env bash
# Gera os binários do selapay (spec 033, D13; ADR 0018): estáticos
# (CGO_ENABLED=0), para darwin, linux e windows em amd64 e arm64, com a
# versão e o commit gravados (selapay version), e o SHA256SUMS.
#
#   scripts/release.sh 0.1.0 [pasta]   # pasta padrão: dist/
#
# Roda na raiz do módulo do CLI (no monorepo, cli/; no repositório
# público, a raiz). Não apaga nada: sobrescreve só os arquivos da versão.
set -euo pipefail

version="${1:-}"
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
	echo "uso: scripts/release.sh <versão sem v, ex.: 0.1.0> [pasta]" >&2
	exit 2
fi
here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="${2:-$here/dist}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
commit="$(git -C "$here" rev-parse --short=12 HEAD 2>/dev/null || echo desconhecido)"

cd "$here"
names=()
for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
	os="${target%/*}"
	arch="${target#*/}"
	name="selapay_${version}_${os}_${arch}"
	if [ "$os" = windows ]; then name="$name.exe"; fi
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
		-ldflags "-s -w -X main.version=$version -X main.commit=$commit" \
		-o "$out/$name" ./cmd/selapay
	names+=("$name")
	echo "release: $name"
done

cd "$out"
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum "${names[@]}" > SHA256SUMS
else
	shasum -a 256 "${names[@]}" > SHA256SUMS
fi
echo "release: SHA256SUMS em $out"
cat SHA256SUMS
