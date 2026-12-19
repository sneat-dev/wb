#!/bin/sh
# Prints the image manifest: the resolved pins of this build.
set -eu
base="$1"
snapshot="$2"
digest="$(cat /tmp/recipe-digest)"
node_version="$(node --version | sed 's/^v//')"
pnpm_version="$(pnpm --version)"
dsh_version="$(/opt/agent/node_modules/.bin/dsh --version | head -n 1 | sed 's/^v//')"
git_version="$(git --version | sed 's/^git version //')"
go_version="$(/usr/local/go/bin/go env GOVERSION | sed 's/^go//')"
platform="linux/$(dpkg --print-architecture)"
printf '{"recipe_digest":"%s","platform":"%s","base_image":"%s","debian_snapshot":"%s","node":"%s","pnpm":"%s","dsh":"%s","git":"%s","go":"%s"}\n' \
  "$digest" "$platform" "$base" "$snapshot" "$node_version" "$pnpm_version" "$dsh_version" "$git_version" "$go_version"
