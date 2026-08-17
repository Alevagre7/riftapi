// Package store is the SQLite repository layer. It owns the database
// connection, schema migrations, and the typed read repositories used by
// the API. Successful scraper writes cross Store.SyncSnapshot only.
//
// The connection uses WAL mode and a single *sql.DB per process. The
// scraper replaces Cards, Sets, published Snapshot metadata, and successful
// Sync Attempt metadata in a single transaction (see Store.SyncSnapshot) so
// the store is never in a partial state.
// See docs/IMPLEMENTATION_PLAN.md §1 for the full design.
package store
