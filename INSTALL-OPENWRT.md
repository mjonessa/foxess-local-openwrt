# Installing foxess-local on an OpenWrt router

This fork adds OpenWrt as a target next to the systemd machines in
[INSTALL.md](INSTALL.md). A router is a natural home for foxess-local: it
already is the inverter's gateway, so the dongle needs no gateway change,
and the IPv6 bypass that INSTALL.md warns about cannot happen because the
router routes IPv6 too.

Developed for a GL.iNet GL-MT6000 (Flint 2) on vanilla OpenWrt 25.12.
Any OpenWrt 22.03 or newer with firewall4 should work on arm64, armv7
or amd64.

## What you need

- **OpenWrt 22.03 or newer with firewall4 (nftables).** GL.iNet's stock
  firmware for the Flint 2 (4.x) is built on OpenWrt 21.02 with iptables,
  which is too old. Use vanilla OpenWrt, or GL's `op24` build.
- About 300 MB free on `/overlay` (the app keeps a 200 MB guard).
- SSH as root.
- The packages the installer adds from the official feed: `bash`,
  `ip-full`, `kmod-nft-tproxy`, `kmod-nft-socket`, `procd-ujail`, and
  `conntrack` unless you pass `--no-conntrack`.

## Install

1. On a PC, download `foxess-local_linux_arm64` (or `_armv7` / `_amd64`),
   `SHA256SUMS` and `SHA256SUMS.minisig` from a release, and verify them
   with minisign as in [INSTALL.md](INSTALL.md) step 2. minisign isn't
   packaged for OpenWrt.
2. Copy the binary and this repository's `deploy/` directory and
   `config.example.toml` to the router:

   ```sh
   scp -O -r deploy config.example.toml foxess-local_linux_arm64 SHA256SUMS root@192.168.2.1:/tmp/foxess/
   ```

3. On the router:

   ```sh
   cd /tmp/foxess
   sh deploy/openwrt/installer-openwrt.sh check
   sh deploy/openwrt/installer-openwrt.sh install --inverter-ip 192.168.2.50 \
       --inverter-mac aa:bb:cc:dd:ee:ff --binary ./foxess-local_linux_arm64
   ```

   `--forward-mode off|telemetry_only|full` picks what the FoxESS cloud
   receives (default `off`). `--jail` runs the app in a ujail mount
   namespace (see below). The installer prints the **installer token once**.

4. Give the dongle a fixed address with a DHCP reservation (LuCI →
   Network → DHCP and DNS → Static Leases), then power-cycle it so its
   cloud connection starts again through the gate.
5. Open `http://192.168.2.1:18080`, sign in with the token, and run the
   setup page. Check everything with:

   ```sh
   /opt/foxess-local/bin/foxess-local doctor -config /etc/foxess-local/config.toml
   ```

## What runs where (systemd → OpenWrt)

| systemd (INSTALL.md) | OpenWrt (this port) |
|---|---|
| `foxess-local.service`, `User=foxess`, `AmbientCapabilities=CAP_NET_ADMIN` | `/etc/init.d/foxess-local` (procd): user `foxess` and only CAP_NET_ADMIN (`/etc/capabilities/foxess-local.json`, through procd-ujail), `no_new_privs` |
| `ExecStartPre=upgrade-guard.sh` | `/usr/local/lib/foxess-local/run.sh` runs the same guard before every start, as `foxess` |
| `Restart=always`, `RestartSec=5` | procd `respawn 3600 5 0` (never gives up, so the guard can count failed starts) |
| `ProtectSystem=strict` and the rest of the sandbox | optional `--jail`: ujail with a read-only root, writable state directory only. Off by default, and less thorough than systemd's sandbox (no system call filter) |
| `foxess-gate-early.service` (boot-time drop, fails closed) | `/etc/init.d/foxess-gate-early`, `START=11`, before firewall4 (19) and the network (20) |
| `foxess-gate.service` | `/etc/init.d/foxess-gate`, `START=21`, re-applied when `lan` comes up |
| `foxess-gate-check.timer` (every 5 min) | a line in root's crontab, status in `/var/run/foxess-gate/status` |
| state in `/var/lib/foxess-local` | `/opt/foxess-local` (OpenWrt's `/var` is RAM) |
| `journalctl -u foxess-local` | `logread -e foxess-local` |

firewall4 rewrites only its own `inet fw4` table on reload, so the gate's
`ip foxess_gate` tables live beside it. banIP coexists with firewall4 the
same way.

## Updates

- **The app:** self-update from the web UI works as on any other install.
  The app downloads the signed release, exits, procd starts the new
  binary, and the guard rolls back after three failed starts. Releases
  come from the repository the binary was built for (`[update] repo`). An
  upstream binary updates to upstream releases. These run fine here,
  because the OpenWrt support is all in the scripts. Only the hints and
  `doctor` output in an upstream binary still name systemd.
- **The scripts:** re-run `installer-openwrt.sh install` from a newer
  checkout. It keeps your config, data and tokens.
- **OpenWrt firmware (sysupgrade):** the installer adds its files to
  `/etc/sysupgrade.conf`, so config, data and scripts survive. Packages
  don't survive: re-run the installer after a sysupgrade to add them back,
  or build them into your image with the firmware selector.

## Things to know

- **The signature is checked on your PC, not on the router.** The installer
  only compares the binary with `SHA256SUMS` when that file is next to it.
- **NTP and DNS are closed to the inverter** since v0.12: it needs neither.
  `ALLOW_NTP=1` or `ALLOW_DNS=1` in `/etc/foxess-local/gate.env` (then
  `/etc/init.d/foxess-gate reload`) opens one. DHCP stays open.
- **A new install shows nothing without a token** (`[access]
  public_read_only = false`). An existing config keeps its setting.
- **Pass `--inverter-mac`.** The router is also the dongle's DHCP server,
  and a DHCP discover comes from 0.0.0.0, so the gate can only let it
  through by MAC. Without the MAC, renewals still pass by address, but a
  dongle that has lost its lease cannot get it back.
- **Flow offloading** (software or hardware) doesn't affect the
  intercepted connection, because TPROXY delivers it to the router
  itself, not forwarded. Power-cycle the dongle after installing so no
  old offloaded flow lingers.
- **The clock check:** OpenWrt has no systemd-timesyncd, so the app reads
  the kernel's NTP state, which busybox `ntpd` keeps. If the setup page
  says it cannot tell, check `/etc/init.d/sysntpd status`.
- **Logs** go to logd's RAM ring buffer, not to disk. For a persistent
  log, set `log_file` in `/etc/config/system`.

## Uninstall

```sh
sh deploy/openwrt/installer-openwrt.sh uninstall          # keeps config and data
sh deploy/openwrt/installer-openwrt.sh uninstall --purge  # removes everything
```
