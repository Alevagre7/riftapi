package scrape

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/health"
	"github.com/xalevagre7/riftapi/internal/store"
)

// Syncer orchestrates a full sync: fetch the upstream gallery, parse
// it, transform each card, enforce Spoiler Season thresholds, and publish
// the candidate atomically to the store. Identical duplicate entries
// emitted by upstream are skipped with a warning; conflicting duplicates
// and structural invariants (non-empty cards, no duplicate Riftbound IDs)
// are enforced inside Store.SyncSnapshot.
// On failure it records only the latest Sync Attempt and sends an alert.
// On success with card changes it logs and alerts the snapshot diff summary.
type Syncer struct {
	Store    *store.Store
	Client   *Client
	Alert    health.AlertSender
	Logger   *slog.Logger
	MinCount int
	Required []string
}

type snapshotCandidate struct {
	Cards     []*domain.Card
	Sets      []*domain.Set
	CardCount int
	BuildID   string
}

// Run executes one Sync Attempt.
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
	if s.Logger == nil {
		s.Logger = slog.Default()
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
	if err := validateThresholds(candidate, s.MinCount, s.Required); err != nil {
		return s.fail(ctx, err)
	}

	diff, err := s.Store.SyncSnapshot(ctx, candidate.Cards, candidate.Sets, store.SnapshotMetadata{
		BuildID: candidate.BuildID,
	})
	if err != nil {
		return s.fail(ctx, fmt.Errorf("sync snapshot: %w", err))
	}

	summary := diff.Summary()
	s.Logger.Info("sync ok",
		"cards", candidate.CardCount,
		"added", len(diff.Added),
		"updated", len(diff.Updated),
		"removed", len(diff.Removed),
		"diff", summary,
	)

	if diff.Changed() {
		alertCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		msg := truncateAlert(fmt.Sprintf("riftapi sync ok: %d cards (%s)", candidate.CardCount, summary))
		if alertErr := s.Alert.Send(alertCtx, msg); alertErr != nil {
			s.Logger.Warn("sync diff alert failed", "err", alertErr)
		}
	}
	return nil
}

func (s *Syncer) fail(_ context.Context, err error) error {
	s.Logger.Error("sync failed", "err", err)
	failureCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if markErr := s.Store.MarkSyncFailed(failureCtx, err); markErr != nil {
		s.Logger.Error("mark failed attempt", "err", markErr)
	}
	message := truncateAlert(fmt.Sprintf("riftapi sync failed: %v", err))
	if alertErr := s.Alert.Send(failureCtx, message); alertErr != nil {
		s.Logger.Warn("alert send failed", "err", alertErr)
	}
	return err
}

func truncateAlert(msg string) string {
	if len(msg) > 4000 {
		return msg[:4000] + "…"
	}
	return msg
}

func (s *Syncer) buildCandidate(page *Page) *snapshotCandidate {
	candidate := &snapshotCandidate{
		Cards:   make([]*domain.Card, 0, len(page.CardJSONs)),
		BuildID: page.BuildID,
	}
	setsByID := make(map[string]*domain.Set)
	seenByID := make(map[string]*domain.Card, len(page.CardJSONs))
	for i, raw := range page.CardJSONs {
		card, err := TransformCard(raw, page.CollectorMaxBySet)
		if err != nil {
			s.Logger.Warn("skip malformed card", "index", i, "err", err)
			continue
		}
		normID := strings.ToLower(strings.TrimSpace(card.RiftboundID))
		if prev, exists := seenByID[normID]; exists {
			if reflect.DeepEqual(prev, card) {
				s.Logger.Warn("skip identical duplicate card", "index", i, "riftbound_id", card.RiftboundID)
				continue
			}
		} else {
			seenByID[normID] = card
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

// validateThresholds enforces only Spoiler Season thresholds (MinCount and
// Required card IDs). Structural invariants (non-empty cards, duplicate IDs)
// live in Store.SyncSnapshot.
func validateThresholds(candidate *snapshotCandidate, minCount int, required []string) error {
	if minCount > 0 && len(candidate.Cards) < minCount {
		return fmt.Errorf("only %d cards parsed, want >= %d", len(candidate.Cards), minCount)
	}
	if len(required) == 0 {
		return nil
	}
	present := make(map[string]struct{}, len(candidate.Cards))
	for _, card := range candidate.Cards {
		present[strings.ToLower(strings.TrimSpace(card.RiftboundID))] = struct{}{}
	}
	for _, requiredID := range required {
		id := strings.ToLower(strings.TrimSpace(requiredID))
		if _, ok := present[id]; !ok {
			return fmt.Errorf("required card %s missing", requiredID)
		}
	}
	return nil
}
