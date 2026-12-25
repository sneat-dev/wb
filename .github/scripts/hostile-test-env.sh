#!/usr/bin/env bash
# Makes the later steps of a CI job run in an environment unlike the usual
# runner, so a test that relies on the machine it runs on fails here and not on
# a developer's Mac or inside an agent session (sneat-co/backstage lesson
# l2026-08-10-1058). A failing test must own the fact it depends on: set the
# time zone, resolve the temporary directory, configure the Git identity.
#
#   hostile-test-env.sh [--agent]
#
# --agent also exports an operating agent's WB_AGENT_* identity. It is for jobs
# that run `go test` directly; `wb coverage` strips those from its tests.
#
# Same settings as hostile_test_environment in strongo/cicd's workflow.yml.
set -euo pipefail

# Short names: a Unix socket path below TMPDIR has at most 107 characters.
root="${RUNNER_TEMP:?}/h"
rm -rf "$root"
mkdir -p "$root/p" "$root/bin"
# macOS reaches its temporary directory through a symlink; Linux does not.
ln -s p "$root/t"
# A module created below a stray go.work needs GOWORK=off to build.
printf 'go 1.21\n' > "$root/p/go.work"
{
  if [ -f "${GIT_CONFIG_GLOBAL:-$HOME/.gitconfig}" ]; then
    printf '[include]\n\tpath = "%s"\n' "${GIT_CONFIG_GLOBAL:-$HOME/.gitconfig}"
  fi
  # No identity from the machine's account, and no `main` by default.
  printf '[user]\n\tuseConfigOnly = true\n'
  printf '[init]\n\tdefaultBranch = hostile-default\n'
  # To an address that cannot exist, so no credential ever applies.
  printf '[url "https://hostile.invalid/"]\n\tinsteadOf = git@github.com:\n'
} > "$root/gitconfig"
printf '#!/bin/sh\necho "hostile test environment: $0 is not the binary under test" >&2\nexit 97\n' > "$root/bin/wb"
chmod 755 "$root/bin/wb"

{
  echo "TZ=Pacific/Kiritimati"
  echo "TMPDIR=$root/t"
  echo "GIT_CONFIG_GLOBAL=$root/gitconfig"
  if [ "${1:-}" = "--agent" ]; then
    echo "WB_AGENT_ID=hostile-session"
    # Alive on every machine, and never the owner of a test's worktree.
    echo "WB_AGENT_PID=1"
    echo "WB_AGENT_RUNTIME=hostile-runtime"
    echo "WB_AGENT_MODEL=hostile-model"
  fi
} | tee -a "${GITHUB_ENV:?}"
echo "$root/bin" >> "${GITHUB_PATH:?}"
