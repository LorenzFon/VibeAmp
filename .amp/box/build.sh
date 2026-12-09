#!/usr/bin/env bash
set -euo pipefail

release=$PWD/bin/box
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# Boxes run Linux x64. Bootstrap Go on the build machine, not on the Box.
go_archive=go1.27.5.linux-amd64.tar.gz
curl -fsSL --retry 3 "https://go.dev/dl/$go_archive" -o "$scratch/$go_archive"
(
  cd "$scratch"
  echo "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91  $go_archive" | sha256sum -c -
  tar -xzf "$go_archive"
)

rm -rf "$release"
mkdir -p "$release"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$scratch/go/bin/go" build -trimpath -ldflags='-s -w' -o "$release/vibe-mcp" ./cmd/vibe-mcp

# Ship a standalone Python and copy the packages into its own site-packages.
# A uv tool install instead would embed the build machine's paths in the venv.
export UV_PYTHON_INSTALL_DIR="$scratch/python"
uv python install --no-bin 3.14
python=$(realpath "$(uv python find --managed-python 3.14)")
cp -a "$(dirname "$(dirname "$python")")" "$release/python"
uv pip install --python "$release/python/bin/python3.14" --link-mode copy \
  --target "$release/python/lib/python3.14/site-packages" mistral-vibe==3.2.2

install -m 755 .amp/box/start .amp/box/vibe "$release/"
"$release/vibe" --version
