# riftapi Runbook

Operational reference for the self-hosted riftapi. Assumes the
deployment described in [`deploy/`](../deploy/): a systemd timer,
the native scraper binary, a long-running API process, Caddy, and a
nightly backup.

## Topology

```
┌────────────────────────┐    ┌────────────────────────────────────────┐
│  playriftbound.com     │    │  your host                              │
│  (the upstream)         │ <─ │  ┌─ riftapi (long-running API process) │
│  HTTPS GET              │    │  └─ riftapi-scraper (one-shot)        │
└────────────────────────┘    └────────────────────────────────────────┘
                                                            │
                                                            ▼
                                                ┌────────────────────────┐
                                                │  any HTTP client        │
                                                │  (bot, app, CLI, …)     │
                                                └────────────────────────┘
```

The API process is long-lived under the host's process supervisor. The
scraper is a one-shot binary run by the systemd timer at 03:00 every
night. Backups run from cron at 04:00, an hour after the scraper.

## Where things live

| Thing | Path |
|---|---|
| Repo (this directory) | `/opt/riftapi` |
| SQLite database | `/data/riftapi.db` (or the configured database path) |
| Backups | `/var/backups/riftapi/` |
| API systemd unit | `/etc/systemd/system/riftapi.service` |
| Scraper systemd units | `/etc/systemd/system/riftapi-scraper.{service,timer}` |
| Sync env vars | `/etc/riftapi/riftapi.env` |
| Caddy config | `/etc/caddy/Caddyfile` (or wherever your distro puts it) |
| API logs | The API supervisor's logs (for systemd, `journalctl -u riftapi`) |
| Sync logs | `journalctl -u riftapi-scraper.service` |
| Backup logs | `/var/log/backup.log` (set up in cron) |

## Flipping the sync toggle

The sync is gated by `RIFTAPI_SYNC_ENABLED=false` by default, so
accidental timer firings outside Spoiler Season are a no-op. To
turn the sync on for a Spoiler Season window:

```bash
# Edit the env file
sudo $EDITOR /etc/riftapi/riftapi.env
# Change: RIFTAPI_SYNC_ENABLED=false → RIFTAPI_SYNC_ENABLED=true

# Trigger one sync immediately (don't wait for 03:00)
sudo systemctl start riftapi-scraper.service

# Check that it succeeded
journalctl -u riftapi-scraper.service -n 50
# Or, after it returns:
curl -s http://localhost:8080/health
# → 200 means reachable (healthy or degraded). 503 means the latest Sync Attempt failed.
```

To turn the sync off again after the release:

```bash
# Edit the env file
sudo $EDITOR /etc/riftapi/riftapi.env
# Change: RIFTAPI_SYNC_ENABLED=true → RIFTAPI_SYNC_ENABLED=false
```

The systemd timer keeps running on the schedule; the env flag is
what stops it from doing anything. The `Persistent=true` setting on
the timer means a missed sync (e.g. the Pi was off at 03:00) will
be retried on the next boot — but only if `RIFTAPI_SYNC_ENABLED=true`.

## Reading the latest Snapshot and Sync Attempt

The `/health` endpoint reports the current published Gallery Snapshot and the
latest Sync Attempt separately. Run from any host on the LAN:

```bash
curl -s http://riftapi.lan/health | jq .
```

```json
{
  "status": "ok",
  "degraded": false,
  "snapshot": {
    "published_at": "2026-07-19T03:00:42Z",
    "card_count": 1178,
    "build_id": "build-abc"
  },
  "last_attempt": {
    "attempted_at": "2026-07-19T03:00:42Z",
    "status": "ok",
    "error": null
  }
}
```

`status` is `ok`, `degraded`, or `error`. `degraded` (HTTP 200) means no
successful Snapshot has met the configured card-count threshold, or no
publication/attempt exists yet. `error` (HTTP 503) means the latest attempt
failed or the store is unreachable. After a failed attempt, `snapshot` still
identifies the prior readable publication; `last_attempt` contains the causal
failure.

For a direct post-mortem, query the split singleton state:

```bash
sqlite3 /data/riftapi.db "SELECT published_at, published_card_count, published_build_id, last_attempt_at, last_attempt_status, substr(last_attempt_error, 1, 80) FROM sync_state"
```

On startup, the store applies the split-state migration once. A legacy
successful state keeps its known publication timestamp, Card count, build ID,
and successful attempt. A legacy failed state keeps only the failure metadata,
derives the current Snapshot Card count from `cards`, and leaves
`published_at` and `build_id` null because those facts were not recoverable.

## Re-running a failed sync

A failed sync is usually upstream (the gallery page changed, bot-protection
kicked in, or the JSON shape drifted). Read the attempt error and recent log:

```bash
journalctl -u riftapi-scraper.service -n 100
sqlite3 /data/riftapi.db "SELECT last_attempt_error FROM sync_state"
```

If the upstream is the problem, wait a few hours and trigger a
retry manually:

```bash
sudo systemctl start riftapi-scraper.service
```

If you suspect a local problem (wrong config, broken DB), inspect
the current snapshot before re-syncing:

```bash
# How many cards do we have?
sqlite3 /data/riftapi.db "SELECT COUNT(*) FROM cards"
# What sets?
sqlite3 /data/riftapi.db "SELECT set_id, card_count FROM sets ORDER BY set_id"
# Is the scraper finding the upstream's HTML? Re-run the service and
# inspect its journal output.
sudo systemctl start riftapi-scraper.service
```

A fresh `riftapi-scraper` run is transactional: it replaces cards and
sets from the latest gallery parse and records success in the same
SQLite transaction. There's no partial-failure mode — either the new
snapshot lands, or the old one stays untouched.

## Restoring from a backup

If the SQLite file is corrupted or you want to roll back to a
specific date, stop the API, replace the file, and restart.

```bash
# 1. Find the backup you want.
ls -lh /var/backups/riftapi/

# 2. Stop the API process and pause the scraper timer while replacing
#    the database.
sudo systemctl stop riftapi
sudo systemctl stop riftapi-scraper.timer

# 3. Replace the database file.
sudo cp /var/backups/riftapi/riftapi-2026-07-19.db /data/riftapi.db
sudo chown riftapi:riftapi /data/riftapi.db

# 4. Restart the API and timer. The new file is picked up on open.
sudo systemctl start riftapi
sudo systemctl start riftapi-scraper.timer
curl -s http://localhost:8080/health
```

If the backup is older than the last successful sync, the next
scheduled sync will *overwrite* the restored data. To prevent that,
turn off the sync until you've decided:

```bash
sudo $EDITOR /etc/riftapi/riftapi.env
# RIFTAPI_SYNC_ENABLED=false
```

## Rotating the Telegram bot token

The bot token lives in `/etc/riftapi/riftapi.env` (the env var
`RIFTAPI_TELEGRAM_BOT_TOKEN`). To rotate:

```bash
# 1. Revoke the old token in BotFather.
# 2. Get the new token from BotFather.
# 3. Update the env file.
sudo $EDITOR /etc/riftapi/riftapi.env
# 4. The next sync run picks up the new token. There is no running
#    process to restart — the sync binary reads the env at start.
```

## Common failure modes

### Sync returns 503 on /health

The `last_attempt.status` is `failed`; `last_attempt.error` has the upstream
response or parse error. The prior `snapshot` remains the data being served.

- **Upstream change**: the gallery page structure moved. The
  scraper's `TransformCard` log line names the offending card
  index. Fix the parser (in `internal/scrape/transform.go` or
  `parse.go`), redeploy, and re-run.
- **Upstream unavailable**: transient. Wait and let the next
  timer fire.
- **MinCount check failed**: the syncer parsed fewer cards than
  `RIFTAPI_SYNC_MIN_CARD_COUNT` (default 1100). This is a strong
  signal the upstream changed. Check the log for the actual count
  parsed and the per-card transform warnings.

### /health returns 200 but the bot can't find a card

The card was probably removed upstream. Confirm with:

```bash
sqlite3 /data/riftapi.db "SELECT riftbound_id, name FROM cards WHERE riftbound_id = 'ogn-123'"
# → empty: the card is not in the local store.
```

The `/cards/{id}` route matches on `riftbound_id` (e.g. `ogn-011`), not on an opaque internal ID. If your consumer was built against an API that used UUIDs or any other internal ID scheme, the lookup-by-id methods will 404. Switch the consumer to pass the `riftbound_id` (a stable, human-readable code like `ogn-011` or `ven-001`) to `/cards/{id}` or `/cards/riftbound/{id}`.

### /cards/search returns nothing for a query that should match

The search uses SQLite `LIKE` on the `text.plain` column, with
the `%query%` pattern. The query is case-insensitive. If the
upstream card's text is `<p>Counter a spell.</p>`, searching for
`counter` matches; searching for `counter a` matches; searching
for `Counter,<br/>a` does not (the comma is there, but `<br/>` is
not part of text.plain). If a query is unexpectedly missing, check
the stored value:

```bash
sqlite3 /data/riftapi.db \
    "SELECT json_extract(payload, '\$.text.plain') FROM cards WHERE riftbound_id = 'ogn-011'"
```

If you want richer search (tokenization, ranking, multi-word
AND/OR), the next step is upgrading to SQLite FTS5 — out of scope
for the MVP.

### Disk full

The SQLite file is ~30 MB and the backup files are ~30 MB each.
On a Pi with a 16 GB SD card, you'll have years of runway. If the
disk does fill up:

1. The backup script will start failing. Check `/var/log/backup.log`.
2. The sync will start failing (SQLite can't write). The Telegram
   alert will fire.

Free up space by lowering the backup retention (`RETENTION_DAYS=3`
in the cron job) or by archiving old backups off-device.

### After a Pi reboot, the timer doesn't fire

The systemd timer has `Persistent=true`, so a missed sync is
retried on next boot — but only if `RIFTAPI_SYNC_ENABLED=true`.
Check both:

```bash
systemctl list-timers riftapi-scraper
# → Next: the upcoming 03:00; Last: the last successful or failed fire.
sudo -u riftapi bash -c 'echo "RIFTAPI_SYNC_ENABLED=$RIFTAPI_SYNC_ENABLED"'
# → The env file value, after `EnvironmentFile=` expansion.
```

If the timer is "loaded but inactive", re-enable it:

```bash
sudo systemctl enable --now riftapi-scraper.timer
```

## Maintenance cadence

| When | What |
|---|---|
| Daily (03:00) | Timer fires; sync runs (or no-ops if `RIFTAPI_SYNC_ENABLED=false`). |
| Daily (04:00) | Cron runs `backup.sh`. |
| Weekly | Skim `journalctl -u riftapi-scraper --since "1 week ago"` for warnings. |
| Per Spoiler Season | Flip `RIFTAPI_SYNC_ENABLED=true` ~1 day before the first reveal; flip back to `false` the day after the set's full release. |
| Per Caddy/Raspbian upgrade | Re-read the Caddyfile; Caddy reloads itself automatically. |
| Per upstream gallery change | Inspect the syncer log, fix the parser, redeploy. |
