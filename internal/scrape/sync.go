package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/health"
	"github.com/xalevagre7/riftapi/internal/store"
)

// Syncer orchestrates a full sync: fetch the upstream gallery, parse
// it, transform each card, and write the result to the store. On any
// failure it updates sync_state and (if configured) sends a Telegram
// alert. A successful Run replaces the store's snapshot with the new
// one in place; the API continues to read the same SQLite file with
// WAL mode, so reads see the new data as it lands.
//
// The Syncer owns no goroutines and is safe to run from a single
// caller (the riftapi-scraper binary, in our case).
type Syncer struct {
	// Store is the local SQLite store the syncer writes to. Required.
	Store *store.Store

	// Client fetches the upstream gallery HTML. Required.
	Client *Client

	// Alert is the destination for failure notifications. The Noop
	// sender is a fine default.
	Alert health.AlertSender

	// MinCount is the minimum number of successfully transformed Cards the
	// candidate must contain. Below this threshold the syncer treats the run
	// as a failure (typically a sign that the upstream page structure changed).
	// The default in the riftapi config is 1100.
	MinCount int

	// Required is the list of riftbound_ids that must be present in the
	// validated candidate for the sync to be considered successful. Acts as a
	// stronger sanity check than MinCount alone. Empty means "no required cards."
	Required []string

	// BuildID is an opaque upstream identifier (the Next.js build
	// id, if available) recorded in sync_state on success. Empty is
	// fine.
	BuildID string
}

// snapshotCandidate is the complete in-memory Gallery Snapshot prepared by
// a Sync Attempt. Its domain values are validated before they are converted
// to persistence rows, so a rejected candidate cannot mutate the store.
type snapshotCandidate struct {
	Cards     []*domain.Card
	Sets      []*domain.Set
	CardCount int
	BuildID   string
}

// Run executes one sync. The returned error is also reflected in the
// store's sync_state and (if Alert is configured) sent to Telegram.
// On success, the store's card and sync_state tables reflect the
// freshly-parsed page.
func (s *Syncer) Run(ctx context.Context) error {
	if s.Store == nil {
		return fmt.Errorf("syncer: Store is required")
	}
	if s.Client == nil {
		return fmt.Errorf("syncer: Client is required")
	}
	if s.Alert == nil {
		s.Alert = health.NoopSender{}
	}

	body, err := s.Client.Fetch(ctx)
	if err != nil {
		return s.fail(ctx, fmt.Errorf("fetch: %w", err))
	}

	page, err := ParsePage(body)
	if err != nil {
		return s.fail(ctx, fmt.Errorf("parse: %w", err))
	}
	candidate := s.buildCandidate(page)
	if err := validateCandidate(candidate, s.MinCount, s.Required); err != nil {
		return s.fail(ctx, err)
	}

	cardRows, setRows, err := candidateRows(candidate)
	if err != nil {
		return s.fail(ctx, err)
	}
	// Cards, sets, and the successful sync state are committed together.
	// Candidate validation happens before this call so a partial upstream
	// payload can never replace the last known-good snapshot.
	if err := s.Store.SyncSnapshot(ctx, cardRows, setRows, candidate.CardCount, candidate.BuildID); err != nil {
		return s.fail(ctx, fmt.Errorf("sync snapshot: %w", err))
	}
	log.Printf("sync ok: %d cards", candidate.CardCount)
	return nil
}

// fail records the error in sync_state, sends a Telegram alert if one
// is configured, and returns the original error so the caller can
// decide what to do (typically: exit non-zero so systemd restarts on
// the next scheduled run).
func (s *Syncer) fail(_ context.Context, err error) error {
	log.Printf("sync failed: %v", err)
	// The caller's context is often the one that timed out. Use a short,
	// independent context so the failure state and alert still have a
	// chance to be recorded after an upstream timeout or cancellation.
	failureCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if markErr := s.Store.SyncState().MarkFailed(failureCtx, err); markErr != nil {
		log.Printf("mark failed: %v", markErr)
	}
	message := fmt.Sprintf("riftapi sync failed: %v", err)
	if len(message) > 4000 {
		message = message[:4000] + "…"
	}
	if alertErr := s.Alert.Send(failureCtx, message); alertErr != nil {
		log.Printf("alert send failed: %v", alertErr)
	}
	return err
}

// buildCandidate transforms every card independently and keeps the valid
// domain Cards. A malformed individual Card is tolerated; whole-candidate
// validation below decides whether the surviving Cards are publishable.
func (s *Syncer) buildCandidate(page *Page) *snapshotCandidate {
	candidate := &snapshotCandidate{
		Cards:   make([]*domain.Card, 0, len(page.CardJSONs)),
		BuildID: s.BuildID,
	}
	setsByID := make(map[string]*domain.Set)
	for i, raw := range page.CardJSONs {
		card, err := TransformCard(raw, page.CollectorMaxBySet)
		if err != nil {
			log.Printf("skip malformed card %d: %v", i, err)
			continue
		}
		candidate.Cards = append(candidate.Cards, card)

		set, ok := setsByID[card.Set.SetID]
		if !ok {
			count := 0
			set = &domain.Set{
				ID:        card.Set.SetID,
				Name:      card.Set.Label,
				SetID:     card.Set.SetID,
				CardCount: &count,
			}
			setsByID[card.Set.SetID] = set
		}
		*set.CardCount = *set.CardCount + 1
	}
	candidate.CardCount = len(candidate.Cards)
	candidate.Sets = make([]*domain.Set, 0, len(setsByID))
	for _, set := range setsByID {
		candidate.Sets = append(candidate.Sets, set)
	}
	sort.Slice(candidate.Sets, func(i, j int) bool {
		return candidate.Sets[i].SetID < candidate.Sets[j].SetID
	})
	return candidate
}

func validateCandidate(candidate *snapshotCandidate, minCount int, required []string) error {
	if candidate == nil || len(candidate.Cards) == 0 {
		return fmt.Errorf("candidate contains no cards")
	}
	if minCount > 0 && len(candidate.Cards) < minCount {
		return fmt.Errorf("only %d cards parsed, want >= %d", len(candidate.Cards), minCount)
	}

	seen := make(map[string]struct{}, len(candidate.Cards))
	for _, card := range candidate.Cards {
		id := strings.ToLower(strings.TrimSpace(card.RiftboundID))
		if id == "" {
			return fmt.Errorf("candidate card has empty Riftbound ID")
		}
		if _, exists := seen[id]; exists {
			return fmt.Errorf("duplicate card id %q in candidate", card.RiftboundID)
		}
		seen[id] = struct{}{}
	}
	for _, requiredID := range required {
		id := strings.ToLower(strings.TrimSpace(requiredID))
		if _, ok := seen[id]; !ok {
			return fmt.Errorf("required card %s missing", requiredID)
		}
	}
	return nil
}

// candidateRows is the only conversion from domain candidate values to
// persistence rows. It runs after all in-memory validation and before the
// store's existing snapshot transaction begins.
func candidateRows(candidate *snapshotCandidate) ([]store.CardRow, []store.SetRow, error) {
	cardRows := make([]store.CardRow, 0, len(candidate.Cards))
	for _, card := range candidate.Cards {
		payload, err := store.EncodeCard(card)
		if err != nil {
			return nil, nil, fmt.Errorf("encode card %s: %w", card.RiftboundID, err)
		}
		cardRows = append(cardRows, store.CardRow{
			RiftboundID:     card.RiftboundID,
			PublicCode:      card.PublicCode,
			SetID:           card.Set.SetID,
			CollectorNumber: card.CollectorNumber,
			Name:            card.Name,
			CleanName:       card.Metadata.CleanName,
			Payload:         payload,
		})
	}

	setRows := make([]store.SetRow, 0, len(candidate.Sets))
	for _, set := range candidate.Sets {
		payload, err := json.Marshal(set)
		if err != nil {
			return nil, nil, fmt.Errorf("encode set %s: %w", set.SetID, err)
		}
		cardCount := 0
		if set.CardCount != nil {
			cardCount = *set.CardCount
		}
		setRows = append(setRows, store.SetRow{
			SetID:     set.SetID,
			CardCount: cardCount,
			Payload:   payload,
		})
	}
	return cardRows, setRows, nil
}
