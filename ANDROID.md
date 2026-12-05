# agentd on Android

Target: under 150 MB RSS in total (idle 40, run peak 60, SQLite cache 8, poller and SSE 10).

## Settled

- Go with cgo and the NDK clang. `CGO_ENABLED=0` breaks DNS on Android (no `/etc/resolv.conf`, falls back to 127.0.0.1:53). A `GOOS=linux` build may die with SIGSYS.
- Vault key in a 0600 file. Protects casual reads and backups, not a same-UID attacker.
- Plain HTTP fetch with the OWASP SSRF rules. No browser, local or remote (headless Chromium is about 1.3 to 1.8 GB per session).
- Telegram long polling is the remote channel: carrier NAT leaves no inbound port.
- A missed schedule run catches up once inside a window. Approvals are allow-once with an expiry.
- One task per chat message and per schedule fire, each with its own cost cap.
- Out: Docker, Composio, WhatsApp, embeddings, speech, MCP, Tailscale and tsnet (until measured), remembered approvals.

## Android constraints

- Run the binary from Termux's home. Shared storage is `noexec`.
- Install Termux, Termux:API and Termux:Boot from one source (F-Droid or GitHub).
- Disable battery optimisation for Termux and Termux:Boot. `termux-wake-lock` is only partial protection.
- Plugged in, the phone mostly avoids Doze. OEM battery managers can still kill Termux.
- Use threads, no forked children, because of the phantom process killer (32 child limit, inferred from secondary sources).
- A phone held at 100% on a charger ages faster. Use the built-in 80% limit, or a Shelly Gen2 plug (`Switch.Set`) with a 40 to 80% band. The band is a design choice. Keep a plug-side timer as fallback.

## Build and run

```bash
CGO_ENABLED=1 GOOS=android GOARCH=arm64 \
  CC="$ANDROID_NDK_HOME/toolchains/llvm/prebuilt/<host-tag>/bin/aarch64-linux-android21-clang" \
  go build -tags sqlite_fts5 -o agentd ./cmd/agentd
```

`<host-tag>` is `darwin-x86_64` on macOS with NDK 27. Built binary: 14.8 MB, arm64 PIE.

Boot script `~/.termux/boot/start-agentd`:

```bash
termux-wake-lock
while true; do
  /data/data/com.termux/files/home/agentd/agentd serve --no-auth >> /data/data/com.termux/files/home/agentd/stdout.log 2>&1
  sleep 5
done
```

`--no-auth` is there for testing: remove it when testing is done. The daemon logs to `~/agentd/agentd.log`, rotated at 1 MiB. `stdout.log` gets only the API token, the serving line and fatal start errors, and is never rotated.

Backup: `agentd backup <path>` (`VACUUM INTO`). Copying `agentd.db` alone loses the WAL. Back up `vault.key` separately, off the phone.

After an edit of `config.toml`, stop the daemon: the loop starts it again. If it does not come back, the error is in `stdout.log`.

Update: back up, stop the daemon, swap the binary. Migrations key on `PRAGMA user_version`: after a migration, restore the backup together with the old binary.

## Device checks (open)

Run on the phone, record Android version, model and Termux build.

1. `grep MemAvailable /proc/meminfo` idle and under load, after reboot and after 24 hours.
2. `grep VmRSS /proc/<pid>/status` after 1 hour idle and after load.
3. Heartbeat every minute, screen off, unplugged, 8 hours. Repeat with the wake lock and with Unrestricted battery.
4. Doze: `adb shell dumpsys deviceidle force-idle`, then `unforce`. Does the heartbeat run?
5. Does the binary start after a reboot with a known locked screen?
6. Battery: `termux-battery-status` every 5 minutes for 24 hours, plus temperature, with and without a charge limit. Is `/sys/class/power_supply/battery/capacity` readable without root?
7. Wall power at idle and under load with a plug meter.
8. Telegram: does `getUpdates` fail with a webhook set? Delete the webhook afterwards.

## Results

Phone: vivo V2250, Android 15, 7.5 GB RAM, 2026-12-05. RSS was read once each, not after an hour of idle.

| Check | Result |
| --- | --- |
| RSS at start (`adb shell`) | 14 to 15 MB |
| RSS after 6 chat runs (`adb shell`) | 21 MB, also the peak |
| RSS at start (Termux) | 14 MB |
| DNS, android with cgo | works |
| DNS, android with `CGO_ENABLED=0` | fails: `lookup ... on [::1]:53: connection refused` |
| linux with `CGO_ENABLED=0` | SIGSYS in `faccessat2`, from `exec.LookPath` |
| `kill -9` on the daemon | the loop restarts it within 7 s |
| Reboot without Termux:Boot | does not start |
| Reboot with Termux:Boot | serving 3 minutes after boot, lock state not recorded |

`cmd/devicecheck/check.sh` repeats the DNS and SIGSYS checks.
