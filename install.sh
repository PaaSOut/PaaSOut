#!/bin/sh
# Install the latest PaaSOut release: curl -fsSL https://PaaSOut.com/install.sh | sh
# Puts the binary in /usr/local/bin (or ~/.local/bin when that isn't writable). Reads only
# GitHub's public release API; set PAASOUT_VERSION=v0.1.0 to pin a version.
set -eu
REPO=${PAASOUT_REPO:-hillelcoren/paasout}
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo "unsupported CPU: $arch" >&2; exit 1 ;; esac
case "$os" in linux|darwin) ;; *) echo "unsupported OS: $os (on Windows, download the zip from GitHub releases)" >&2; exit 1 ;; esac
version=${PAASOUT_VERSION:-$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)}
[ -n "$version" ] || { echo "couldn't find the latest release" >&2; exit 1; }
file="paasout_${version#v}_${os}_${arch}.tar.gz"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
echo "downloading paasout $version ($os/$arch)"
curl -fsSL -o "$tmp/$file" "https://github.com/$REPO/releases/download/$version/$file"
curl -fsSL -o "$tmp/checksums.txt" "https://github.com/$REPO/releases/download/$version/checksums.txt"
(cd "$tmp" && grep " $file\$" checksums.txt | { if command -v sha256sum >/dev/null; then sha256sum -c -; else shasum -a 256 -c -; fi; }) >/dev/null || { echo "checksum mismatch" >&2; exit 1; }
tar -xzf "$tmp/$file" -C "$tmp" paasout
dest=/usr/local/bin; [ -w "$dest" ] || { dest="$HOME/.local/bin"; mkdir -p "$dest"; }
install -m 755 "$tmp/paasout" "$dest/paasout"
echo "installed $dest/paasout"; "$dest/paasout" version
