# Supplement Playriftbound.com Gallery with Piltover Archive Overlay

Date: 2026-12-27

## Context

`playriftbound.com/en-us/card-gallery/` remains the authoritative official card
gallery (see ADR-0001), but during Spoiler Season new sets (e.g. `LGC` / Legacy)
and promotional or missing prints (Nexus Night promos, Arcane Box Set, Worlds
promos, missing runes/tokens) appear on Piltover Archive earlier than — or
outside of — the official gallery.

## Decision

Keep `playriftbound.com` as the primary, authoritative source and add an
opt-in, best-effort supplemental overlay (`RIFTAPI_PILTOVER_ENABLED=true`) in
`riftapi-scraper` that reads paginated `/cards` RSC payloads from
`piltoverarchive.com`:

- **Official precedence**: every official `playriftbound.com` card always wins
  on matching normalized `riftbound_id` (Piltover Archive trailing `*` on
  signed overnumbered cards normalizes to `-star` to match Riot IDs).
- **Threshold isolation**: `MinCount` and `Required` thresholds are validated
  strictly against the official gallery before merging overlay cards.
- **Graceful degradation**: any fetch or parse error from Piltover Archive logs
  a warning and sends a non-fatal alert, while the official snapshot still
  publishes cleanly.
- **Source attribution & clean handover**: overlay cards carry
  `metadata.source = "piltoverarchive"`; official cards omit `metadata.source`.
  When a spoiler graduates to `playriftbound.com`, the official record replaces
  it while `card_seen_history` preserves the original `first_seen_at` so `/new`
  does not resurface it.

## Consequences

- Consumers (`riftbot`) automatically serve early spoilers and promos across
  `/new`, `/card`, `/search`, and inline queries, while flagging preliminary
  overlay cards via `metadata.source`.
- Parsing Next.js App Router RSC chunks (`self.__next_f`) is more fragile than
  `__NEXT_DATA__` and subject to Piltover Archive site changes or ToS
  restrictions; the best-effort boundary ensures official syncs remain
  unaffected if the overlay breaks or is disabled.
