#!/bin/sh
# PaaSOut installer
#
#   curl -fsSL https://PaaSOut.com/install.sh | sh
#
# What it does, in order:
#   1. Checks your OS and CPU: Linux or macOS, on amd64 or arm64.
#   2. Asks GitHub's public API which release is the latest.
#   3. Downloads that release and its checksums from github.com into a temporary folder.
#   4. Verifies the download's SHA-256 checksum, and stops if it doesn't match.
#   5. Installs the paasout binary to /usr/local/bin, or ~/.local/bin if that isn't writable.
# It never uses sudo, and it only talks to api.github.com and github.com.
#
# Options: PAASOUT_VERSION=v0.1.0 installs that version instead of the latest.
set -eu
REPO=${PAASOUT_REPO:-hillelcoren/paasout}

# 1. Check your OS and CPU.
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "unsupported CPU: $arch" >&2; exit 1 ;;
esac
case "$os" in
  linux | darwin) ;;
  *) echo "unsupported OS: $os (on Windows, download the zip from GitHub releases)" >&2; exit 1 ;;
esac

# 2. Ask GitHub which release is the latest (unless PAASOUT_VERSION names one).
if [ -n "${PAASOUT_VERSION:-}" ]; then
  version=$PAASOUT_VERSION
else
  version=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" |
    sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
fi
[ -n "$version" ] || { echo "couldn't find the latest release" >&2; exit 1; }

# 3. Download the release and its checksums into a temporary folder, deleted when this ends.
file="paasout_${version#v}_${os}_${arch}.tar.gz"
url="https://github.com/$REPO/releases/download/$version"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
echo "downloading paasout $version ($os/$arch)"
curl -fsSL -o "$tmp/$file" "$url/$file"
curl -fsSL -o "$tmp/checksums.txt" "$url/checksums.txt"

# 4. Verify the SHA-256 checksum: stop, installing nothing, if it doesn't match.
cd "$tmp"
if command -v sha256sum >/dev/null; then sum="sha256sum"; else sum="shasum -a 256"; fi
grep " $file\$" checksums.txt | $sum -c - >/dev/null || { echo "checksum mismatch: nothing installed" >&2; exit 1; }

# 5. Install the one binary: /usr/local/bin if you can write there, else ~/.local/bin. No sudo.
tar -xzf "$file" paasout
dest=/usr/local/bin
if [ ! -w "$dest" ]; then
  dest="$HOME/.local/bin"
  mkdir -p "$dest"
fi
install -m 755 paasout "$dest/paasout"

# 6. Done: say where it went, and check it runs.
echo "installed $dest/paasout"
case ":$PATH:" in *":$dest:"*) ;; *) echo "add $dest to your PATH to run paasout from anywhere" ;; esac
"$dest/paasout" version
