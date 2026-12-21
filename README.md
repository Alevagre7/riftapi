# riftapi

Self-hosted read-only HTTP API that serves structured card data for the Riftbound TCG. Data is populated by scraping `playriftbound.com` and stored in a local SQLite database. The API serves requests without calling any upstream at request time.

This project was created under Riot Games' "Legal Jibber Jabber" policy using assets owned by Riot Games. Riot Games does not endorse or sponsor this project.

## What is this?

riftapi is a self-hosted API for Riftbound card data. You run the two binaries on a host of your choice, and they expose a JSON API you can query from any HTTP client — a Telegram bot, a web app, a CLI, a static site, an internal tool. By self-hosting, the data lives on infrastructure you control and the runtime request path never depends on a third-party service (the upstream is only consulted at sync time, which you control).

The API is read-only. The sync binary is the only writer to the local SQLite file; it runs from any scheduler you choose (cron, systemd timer, Kubernetes CronJob, GitHub Actions schedule, …) and is gated by the `RIFTAPI_SYNC_ENABLED` env var so it only runs when you want it to.

The JSON shape is the natural shape of the data on `playriftbound.com/en-us/card-gallery/` — one record per card, with classification, attributes, text, media, and set metadata. The shape is stable across syncs (the upstream is HTML rendered from a structured `__NEXT_DATA__` blob), so consumers can rely on it.

`riftapi` also tracks `first_seen_at` and `updated_at` (canonical UTC RFC3339) per Card across Sync Attempts without mutating the stored Card JSON. At read time, `updated_at` is projected into `metadata.updated_on` across all Card endpoints (`/cards`, `/cards/search`, `/cards/random`, `/cards/name`, `/cards/riftbound/{id}`, `/cards/{id}`, and `/cards/variants/{riftbound_id}`); pre-migration unchanged Cards remain `null`. Use `GET /cards?updated_since=...` (RFC3339 or `YYYY-MM-DD`) to query newly added or modified Cards.

## Endpoints

| Method | Path | Returns |
|---|---|---|
| GET | `/` | API info, Legal Jibber Jabber attribution. |
| GET | `/health` | 200 when the store is reachable (healthy or degraded), 503 after a failed Sync Attempt or store error; response separates `snapshot` and `last_attempt`. |
| GET | `/cards` | Paginated, sortable (`name`, `collector_number`, `set_id`), composable filters: `set_id`, `type`, `rarity`, `domain`, `energy`, `might`, `power`, `tag`, `alternate_art`, `overnumbered`, `signature`, `updated_since` (RFC3339 normalized to UTC or `YYYY-MM-DD`; defaults sort to `updated_at DESC, name ASC` when `sort` is omitted). |
| GET | `/cards/random` | Returns one card chosen uniformly at random (`Cache-Control: no-store`). |
| GET | `/cards/variants/{riftbound_id}` | Groups all cards sharing the target card's `set_id` and `collector_number`. |
| GET | `/cards/{id}` | Lookup by `riftbound_id` (e.g. `ogn-011`). |
| GET | `/cards/name?fuzzy=X` / `?exact=X` | Name search (LIKE substring with wildcard escaping or case-insensitive exact match). |
| GET | `/cards/riftbound/{id}` | Lookup by `riftbound_id`, returns an array. |
| GET | `/cards/search?query=X` | Ranked SQLite FTS5 search across `name`, `clean_name`, and `text.plain` (with safe query escaping and all composable `GET /cards` filters). |
| GET | `/cards/tcgplayer/{id}` | Always 404 — external-service IDs are not present in the upstream data (see ADR-0001). |
| GET | `/sets` | Paginated. |
| GET | `/sets/{id}` | Always 404 — the project does not generate opaque internal IDs for sets. |
| GET | `/sets/set-id/{set_id}` | Lookup by upstream set code (e.g. `ogn`). |
| GET | `/sets/tcgplayer/{id}` / `/sets/cardmarket/{id}` | Always 404. |
| GET | `/index/card-names` | All card names, sorted. |
| GET | `/index/keywords` | Distinct `[Keyword]` tokens extracted from card `text.plain`, sorted. |
| GET | `/index/{types,supertypes,rarities,artists,energy,might,power}` | Distinct values of the field across all cards. |
| GET | `/index/{domains,tags}` | Distinct values from JSON array fields. |

All deterministic read endpoints (`/cards*` except `/cards/random`, `/sets*`, `/index*`) emit snapshot-derived `ETag` and `Last-Modified` headers and answer matching conditional requests with `304 Not Modified`.

CORS is open by default.

## What's in the box

- `cmd/riftapi` — the read-only HTTP API server.
- `cmd/riftapi-scraper` — the scraper; pulls `__NEXT_DATA__` from `playriftbound.com/en-us/card-gallery/`, transforms it into the card data shape, and replaces the Gallery Snapshot atomically while recording the latest Sync Attempt.
- `internal/api` — HTTP handlers, one per endpoint. CORS middleware.
- `internal/scrape` — upstream HTTP client (with retry/backoff), `__NEXT_DATA__` parser, gallery → card-data transformer (TDD), syncer.
- `internal/store` — SQLite repository (WAL mode, transactional `SyncSnapshot` and split Snapshot/Sync Attempt state).
- `internal/health` — shared Snapshot health predicate and Telegram alert sender.
- `internal/domain` — Card, Set, Snapshot, Sync Attempt, and Index types.
- `internal/config` — env-var loader.
- `deploy/` — example ops files: systemd units, a Caddyfile, a backup script. **These are starting points**, not the only way to deploy. See [deploy/README.md](deploy/README.md).

## Quick start (local dev)

```bash
# 1. Install Go 1.25+ if you don't have it.
# 2. Build both binaries.
make build
# 3. Configure. Copy the example and edit.
cp riftapi.example.env .env
$EDITOR .env
# 4. Load the env file in this shell. The binaries read environment variables;
#    they do not implicitly parse .env files.
set -a; . ./.env; set +a
# 5. Create the local data directory (the store also creates missing parents).
mkdir -p data
# 6. One-shot sync against live upstream.
RIFTAPI_DATABASE_PATH=./data/riftapi.db ./bin/riftapi-scraper
# Or run the built-in daily wall-clock scheduler (uses TZ, default UTC; embeds tzdata):
RIFTAPI_DATABASE_PATH=./data/riftapi.db TZ=Europe/Madrid ./bin/riftapi-scraper --schedule 03:00
# Check the scheduler heartbeat (/tmp/scheduler-alive < 120s old):
./bin/riftapi-scraper --healthcheck
# 7. Run the API.
RIFTAPI_DATABASE_PATH=./data/riftapi.db ./bin/riftapi
# 8. Hit it.
curl localhost:8080/cards/riftbound/ogn-011 | jq .
curl localhost:8080/health | jq .
```

## Running

The two binaries are self-contained static Go programs. They can run
anywhere that can reach `playriftbound.com` (for the sync) and
listen on a TCP port (for the API). Some options:

- **Direct on a host** — run the two binaries under your init
  system of choice (systemd, runit, s6, launchd, …). The example
  units in `deploy/systemd/` are one such configuration.
- **Docker** — build the long-running API image with
  `docker build --target api -t riftapi:latest .`, or build the
  one-shot scraper with `--target sync`. A named volume is writable by
  the image's non-root user; for a bind mount, make the host directory
  writable by UID 65532. Pass the environment from `riftapi.example.env`.
- **Kubernetes** — the API is a stateless Deployment; the sync is
  a CronJob that runs `riftapi-scraper` against a PersistentVolume
  for the SQLite file.
- **A VM, a serverless function, your laptop, anywhere** — the
  binaries don't care.

See [docs/RUNBOOK.md](docs/RUNBOOK.md) for the operations side
(reading /health, re-running a failed sync, restoring from
backup, common failure modes).

## Configuration

All runtime configuration is via environment variables — see
[riftapi.example.env](riftapi.example.env) for the full list with
defaults. The key ones:

| Variable | Purpose |
|---|---|
| `RIFTAPI_DATABASE_PATH` | Path to the SQLite file. Defaults to `/data/riftapi.db` in the container image. |
| `RIFTAPI_API_BIND` / `RIFTAPI_API_PORT` | Where the API listens. Defaults to `0.0.0.0:8080`. |
| `RIFTAPI_SYNC_ENABLED` | Master switch for the sync. Default off. Flip to `true` for the duration of a Spoiler Season. |
| `RIFTAPI_SCRAPE_USER_AGENT` | User-Agent header for the upstream HTTP request. Include contact info per upstream norms. |
| `RIFTAPI_TELEGRAM_*` | Alert destination (bot token, chat id, on/off switch). Optional; sync runs fine without alerts. |

## Tests

```bash
make test                              # full suite
go test -race -count=1 ./internal/store/...    # data layer
go test -race -count=1 ./internal/scrape/...   # scraper + transformer (TDD)
go test -race -count=1 ./internal/health/...   # alert sender
go test -race -count=1 ./internal/api/...      # HTTP endpoints
```

## Development

A browser-based test UI is at `dev/test-page.html`. It calls the live API at `http://127.0.0.1:18080` (adjust the base URL in the page header as needed) with all bot-facing endpoints wired up.

To use it:

1. Start the API: `go run ./cmd/riftapi`
2. Serve the dev directory: `python3 -m http.server 18081 -d dev`
3. Open `http://127.0.0.1:18081/test-page.html` in a browser

CORS is already open on the API, so cross-origin requests from `file://` or any origin work without extra config. The page is self-contained vanilla HTML/JS — no build step, no external dependencies.

## Documentation

- [CONTEXT.md](CONTEXT.md) — domain glossary (Riftbound, Card, Set, Spoiler Season, …).
- [docs/adr/](docs/adr/) — architectural decision records.
- [docs/research/playriftbound-card-gallery.md](docs/research/playriftbound-card-gallery.md) — structural report on the upstream.
- [docs/IMPLEMENTATION_PLAN.md](docs/IMPLEMENTATION_PLAN.md) — phased build plan, verification gates.
- [docs/RUNBOOK.md](docs/RUNBOOK.md) — daily operations, failure modes, recovery.
- [deploy/README.md](deploy/README.md) — how to use the example ops files (systemd, Caddy, backup).

## Status

The core scraper, transactional store, full API surface, and operational
baseline are implemented. Optional follow-ups from the historical
[implementation plan](docs/IMPLEMENTATION_PLAN.md) remain outside the MVP.
