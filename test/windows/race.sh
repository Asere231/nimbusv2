#!/usr/bin/env bash
# The race check, on a Windows PC. Go's race detector needs a C compiler, which
# Windows has not and an Ubuntu under WSL has:
#
#   wsl -d Ubuntu -- bash test/windows/race.sh                    # everything
#   wsl -d Ubuntu -- bash test/windows/race.sh ./internal/gcp     # one package
#
# It needs gcc and Go for Linux in WSL: on the PATH, or at ~/sdk/go*/bin. The
# tree is copied into WSL first, uncommitted changes with it, because reading it
# through /mnt/c is slow and has no Unix file modes.
#
# One package runs at a time and all of them have a memory limit together: WSL
# shares its memory with Docker Desktop, and without a limit the largest package
# took 4.6 GB and the system killed it (2026-12-27).
#
# That has a lasting effect: the kill is counted against the group WSL's own
# processes are in, and systemd then ends that group, and every session with it, 90
# seconds after each start of Ubuntu. Only a restart of WSL clears the count, and
# `wsl --shutdown` stops Docker Desktop too.
set -euo pipefail
cd "$(dirname "$0")/../.."
go=$(command -v go || ls -d ~/sdk/go*/bin/go 2>/dev/null | sort -V | tail -1 || true)
[ -n "$go" ] || { echo "race.sh: no Go for Linux on the PATH or in ~/sdk" >&2; exit 2; }
command -v gcc >/dev/null || { echo "race.sh: no gcc; sudo apt install gcc" >&2; exit 2; }
if grep -qs '^oom_kill [1-9]' /sys/fs/cgroup/init.scope/memory.events; then
  echo "race.sh: WSL ran out of memory since it was started, and Ubuntu now ends every session after 90 seconds. Restart the PC, or run wsl --shutdown, which stops Docker Desktop too" >&2; exit 2
fi
copy=$(mktemp -d "${TMPDIR:-/var/tmp}/nimbus-race.XXXXXX")
trap 'rm -rf "$copy"' EXIT
tar -c --exclude=.git --exclude=./bin --exclude=node_modules --exclude=.terraform --exclude='*.tfstate*' . | tar -x -C "$copy"
cd "$copy"
# WSL may have been started by this very command, and its user's systemd takes a
# moment. No limit means no run.
for try in 1 2 3 4 5 6 7 8 9 10; do
  systemd-run --user --scope -q true 2>/dev/null && break
  [ "$try" -lt 10 ] || { echo "race.sh: systemd gives no memory limit here, and without one this could stop Docker Desktop" >&2; exit 2; }
  sleep 1
done
limit=(systemd-run --user --scope -q -p MemoryMax="${RACE_MEMORY:-5G}" -p MemorySwapMax=0)
[ $# -gt 0 ] || set -- ./...
GOMEMLIMIT="${RACE_GOMEMLIMIT:-2GiB}" "${limit[@]}" "$go" test -race -p 1 -cpu "${RACE_CPU:-4}" "$@"
