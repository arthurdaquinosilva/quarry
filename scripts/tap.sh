#!/bin/sh
# tap.sh VERSION TAPDIR: point the Homebrew formula in TAPDIR at release
# VERSION (v1.2.3), from dist/SHA256SUMS and the man page at that tag.
# Run after `make dist` and the release; commit and push TAPDIR yourself.
set -eu
v=$1 tap=$2
sums=dist/SHA256SUMS
sum() { awk -v f="quarry-$1" '$2 == f { print $1 }' "$sums"; }
man=$(curl -fsSL "https://raw.githubusercontent.com/arthurdaquinosilva/quarry/$v/docs/quarry.1" | shasum -a 256 | cut -d' ' -f1)
f="$tap/Formula/quarry.rb"
sed -i.bak -E \
	-e "s|download/v[0-9.]+/|download/$v/|g" \
	-e "s|quarry/v[0-9.]+/docs|quarry/$v/docs|" \
	"$f"
for target in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64; do
	s=$(sum "$target")
	[ -n "$s" ] || { echo "no checksum for $target in $sums" >&2; exit 1; }
	# The sha256 line follows its url line.
	awk -v t="quarry-$target\"" -v s="$s" '{ print } index($0, t) { getline; sub(/"[0-9a-f]+"/, "\"" s "\""); print }' "$f" > "$f.new" && mv "$f.new" "$f"
done
awk -v s="$man" '{ print } /quarry\.1"/ { getline; sub(/"[0-9a-f]+"/, "\"" s "\""); print }' "$f" > "$f.new" && mv "$f.new" "$f"
rm -f "$f.bak"
echo "updated $f to $v"
