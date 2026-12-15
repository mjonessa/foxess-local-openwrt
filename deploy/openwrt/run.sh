#!/bin/sh
# foxess-local launcher on OpenWrt — what systemd's ExecStartPre= +
# ExecStart= do in foxess-local.service. Run by procd as the foxess user
# (install: /usr/local/lib/foxess-local/run.sh, root 0755): the upgrade
# guard counts this start (and rolls a failing self-upgrade back), then
# the app replaces this shell, keeping its ambient CAP_NET_ADMIN.
STATE_DIR="${STATE_DIR:-/opt/foxess-local}"
BIN_DIR="$STATE_DIR/bin" /usr/local/lib/foxess-local/upgrade-guard.sh
exec "$STATE_DIR/bin/foxess-local" run -config /etc/foxess-local/config.toml
