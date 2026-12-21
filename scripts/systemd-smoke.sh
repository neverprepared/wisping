#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
#
# Runs the built binary under the packaged systemd unit, once in each ICMP
# socket mode, and fails unless the service ran as a non-root user, opened
# the expected kind of socket, reloaded its config, and stored rounds in
# which pings were answered.
#
# For CI and throwaway machines only. It uses sudo, overwrites
# /usr/local/bin/wisping, /etc/wisping and the wisping unit, changes
# net.ipv4.ping_group_range for the duration, and removes all of it again.
set -euo pipefail
cd "$(dirname "$0")/.."

if [ ! -x bin/wisping ]; then
  echo "bin/wisping is missing: run 'make build' first" >&2
  exit 1
fi

saved_range=$(sysctl -n net.ipv4.ping_group_range | tr '\t' ' ')
cleanup() {
  sudo systemctl stop wisping 2>/dev/null || true
  sudo rm -f /etc/systemd/system/wisping.service /usr/local/bin/wisping
  sudo rm -rf /etc/wisping /var/lib/private/wisping /var/lib/wisping
  sudo systemctl daemon-reload
  sudo sysctl -q -w net.ipv4.ping_group_range="$saved_range"
}
trap cleanup EXIT

sudo install -m 0755 bin/wisping /usr/local/bin/wisping
sudo install -d -m 0755 /etc/wisping
sudo tee /etc/wisping/wisping.yaml >/dev/null <<'YAML'
targets:
  loopback:
    probe: icmp
    host: 127.0.0.1
    interval: 3s
    pings: 2
    spacing: 100ms
    timeout: 500ms
YAML
sudo chmod 0644 /etc/wisping/wisping.yaml
sudo install -m 0644 packaging/systemd/wisping.service /etc/systemd/system/wisping.service
sudo systemctl daemon-reload

# check <ping_group_range> <expected socket mode>
check() {
  local range=$1 mode=$2 run pid user log
  echo "== ping_group_range \"$range\": expecting a $mode socket"
  sudo sysctl -q -w net.ipv4.ping_group_range="$range"
  sudo systemctl start wisping
  # The invocation ID selects this run's log lines and no earlier run's.
  run=$(systemctl show -p InvocationID --value wisping)
  sleep 8 # two or three 3-second slots

  if ! systemctl is-active --quiet wisping; then
    sudo journalctl _SYSTEMD_INVOCATION_ID="$run" --no-pager -o cat
    echo "FAIL: the service is not running" >&2
    return 1
  fi
  pid=$(systemctl show -p MainPID --value wisping)
  user=$(ps -o user= -p "$pid")
  sudo systemctl reload wisping
  sleep 1
  sudo systemctl stop wisping
  sudo journalctl --sync # the last lines may not have reached the journal yet

  log=$(sudo journalctl _SYSTEMD_INVOCATION_ID="$run" --no-pager -o cat)
  echo "$log"
  if [ "$user" = root ]; then
    echo "FAIL: the service ran as root" >&2
    return 1
  fi
  grep -q "opened ICMP socket.*mode=$mode" <<<"$log" || { echo "FAIL: no $mode socket was opened" >&2; return 1; }
  grep -q "config reloaded" <<<"$log" || { echo "FAIL: reload did nothing" >&2; return 1; }
  grep -Eq "wisping stopped.* stored=[1-9]" <<<"$log" || { echo "FAIL: no rounds were stored" >&2; return 1; }
  # A round is stored even when every ping in it was lost, so stored rounds
  # alone do not show that pinging works.
  grep -Eq "wisping stopped.* answered=[1-9]" <<<"$log" || { echo "FAIL: no ping was answered" >&2; return 1; }
  echo "ok: ran as $user with a $mode socket"
}

check "0 2147483647" datagram
check "1 0" raw
