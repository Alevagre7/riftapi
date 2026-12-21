package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/store"
)

// writeJSON serialises body to JSON and writes it with the given status.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// writeRawJSON writes pre-serialised JSON bytes directly.
func writeRawJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeError sends a structured {error, message} JSON error response.
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{
		"error":   http.StatusText(status),
		"message": message,
	})
}

// internalError logs err server-side and returns a redacted 500 response.
func (s *Server) internalError(w http.ResponseWriter, r *http.Request, msg string, err error) {
	s.logger.Error(msg, "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

// writeListEnvelope writes the unified paginated list/search response shape
// with store.NormalizePagination clamping (page>=1, size in [1,100], default 50).
func writeListEnvelope(w http.ResponseWriter, items []json.RawMessage, total, page, size int) {
	if items == nil {
		items = []json.RawMessage{}
	}
	normPage, normSize, _ := store.NormalizePagination(page, size)
	pages := 0
	if total > 0 && normSize > 0 {
		pages = (total + normSize - 1) / normSize
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": total,
		"page":  normPage,
		"size":  normSize,
		"pages": pages,
	})
}

// writeCardEnvelope converts CardRows to raw JSON items and emits the unified
// paginated response envelope.
func writeCardEnvelope(w http.ResponseWriter, rows []*store.CardRow, total, page, size int) {
	items := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.Payload)
	}
	writeListEnvelope(w, items, total, page, size)
}

// checkSnapshotCache sets ETag and Last-Modified headers derived from the
// committed Gallery Snapshot metadata and writes 304 Not Modified when the
// client's conditional headers match. Returns true when the response has been
// fully handled (304 sent).
func (s *Server) checkSnapshotCache(w http.ResponseWriter, r *http.Request) bool {
	state, err := s.store.GetHealthState(r.Context())
	if err != nil || state == nil || state.Snapshot == nil {
		return false
	}
	snap := state.Snapshot
	var versionParts []string
	if snap.BuildID != nil && *snap.BuildID != "" {
		versionParts = append(versionParts, "b:"+*snap.BuildID)
	}
	if snap.PublishedAt != nil {
		versionParts = append(versionParts, "p:"+snap.PublishedAt.UTC().Format(time.RFC3339))
	}
	if snap.CardCount != nil {
		versionParts = append(versionParts, fmt.Sprintf("c:%d", *snap.CardCount))
	}
	if len(versionParts) == 0 {
		return false
	}

	sum := sha256.Sum256([]byte(strings.Join(versionParts, "|") + "|" + r.URL.RequestURI()))
	etag := fmt.Sprintf(`W/"%s"`, hex.EncodeToString(sum[:8]))
	w.Header().Set("ETag", etag)
	if snap.PublishedAt != nil {
		w.Header().Set("Last-Modified", snap.PublishedAt.UTC().Format(http.TimeFormat))
	}

	if inm := r.Header.Get("If-None-Match"); inm != "" {
		if etagMatches(inm, etag) {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
		return false
	}
	if ims := r.Header.Get("If-Modified-Since"); ims != "" && snap.PublishedAt != nil {
		if t, err := http.ParseTime(ims); err == nil {
			if !snap.PublishedAt.UTC().Truncate(time.Second).After(t.UTC()) {
				w.WriteHeader(http.StatusNotModified)
				return true
			}
		}
	}
	return false
}

func etagMatches(ifNoneMatch, etag string) bool {
	target := normalizeETag(etag)
	for _, candidate := range strings.Split(ifNoneMatch, ",") {
		c := strings.TrimSpace(candidate)
		if c == "*" {
			return true
		}
		if normalizeETag(c) == target {
			return true
		}
	}
	return false
}

func normalizeETag(tag string) string {
	return strings.TrimPrefix(strings.TrimSpace(tag), "W/")
}
