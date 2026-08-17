// Package health owns shared Gallery Snapshot health decisions and the
// Telegram alert path that fires when a Sync Attempt fails.
//
// Two entry points:
//
//   - check.go — decides whether a published Snapshot and latest Sync Attempt satisfy
//     the API's configured health threshold.
//   - alert.go — sends a one-line message to a Telegram chat when the
//     sync job's health check fails. The bot token and chat
//     id are read from the environment; the alert is a
//     no-op when alerts are disabled or unconfigured.
//
// Only the scraper passes the Telegram token to the alert sender. The API
// never uses it, which keeps the read-only API free of write-capable secrets.
package health
