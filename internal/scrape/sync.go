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

const (
	// defaultDuplicateRetries is the number of additional HTML ISR fetches
	// attempted after an initial gallery render exhibits identical duplicate
	// cards (caused by upstream offset pagination without a tie-breaker).
	defaultDuplicateRetries = 5
	// defaultDuplicateRetryDelay waits long enough for Netlify/Next.js ISR edge
	// cache (~15-20s) to serve a freshly revalidated render.
	defaultDuplicateRetryDelay = 22 * time.Second
)

// Syncer orchestrates a full sync: fetch the upstream gallery, parse
// it, transform each card, enforce Spoiler Season thresholds, and publish
// the candidate atomically to the store.
//
// When upstream emits identical duplicate cards (an upstream SSR pagination
// boundary bug where one card is duplicated and another card of the same name
// is dropped), Syncer does NOT publish the incomplete snapshot; instead it
// queries /_next/data/{buildID}/en-us/card-gallery.json and retries across
// fresh HTML ISR renders until it obtains either a duplicate-free render or a
// conflict-free union across matching-buildId renders that recovers the full
// slot count. Conflicting duplicates and unrecoverable duplicates are still
// passed to Store.SyncSnapshot for strict rejection so the prior complete
// snapshot is preserved.
//
// On failure it records only the latest Sync Attempt and sends an alert.
// On success with card changes it logs and alerts the snapshot diff summary.
// OverlaySource provides supplemental cards (such as early spoilers or promos)
// that are merged into a Gallery Snapshot only when their Riftbound ID is not
// already present in the official playriftbound.com gallery.
type OverlaySource interface {
	FetchCards(ctx context.Context) ([]*domain.Card, error)
}

type Syncer struct {
	Store               *store.Store
	Client              *Client
	Overlay             OverlaySource
	Alert               health.AlertSender
	Logger              *slog.Logger
	MinCount            int
	Required            []string
	DuplicateRetries    int           // 0 uses defaultDuplicateRetries; < 0 disables HTML retries
	DuplicateRetryDelay time.Duration // <= 0 uses defaultDuplicateRetryDelay
}

type snapshotCandidate struct {
	Cards     []*domain.Card
	Sets      []*domain.Set
	CardCount int
	BuildID   string
}

type renderedPage struct {
	buildID       string
	cards         []*domain.Card
	uniqueByID    map[string]*domain.Card
	uniqueOrder   []string
	identicalDups int
	hasConflict   bool
}

func (r *renderedPage) expectedCards() int {
	return len(r.cards)
}

func (r *renderedPage) isClean() bool {
	return !r.hasConflict && r.identicalDups == 0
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
	candidate, err := s.resolveCandidate(ctx, page)
	if err != nil {
		return s.fail(ctx, err)
	}
	if err := validateThresholds(candidate, s.MinCount, s.Required); err != nil {
		return s.fail(ctx, err)
	}

	candidate = s.mergeOverlay(ctx, candidate)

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

func (s *Syncer) mergeOverlay(ctx context.Context, official *snapshotCandidate) *snapshotCandidate {
	if s.Overlay == nil {
		return official
	}
	overlayCards, err := s.Overlay.FetchCards(ctx)
	if err != nil {
		s.Logger.Warn("overlay source failed; publishing official snapshot only", "err", err)
		alertCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		msg := truncateAlert(fmt.Sprintf("riftapi overlay warning (official sync proceeding): %v", err))
		if alertErr := s.Alert.Send(alertCtx, msg); alertErr != nil {
			s.Logger.Warn("overlay warning alert failed", "err", alertErr)
		}
		return official
	}

	present := make(map[string]struct{}, len(official.Cards))
	for _, card := range official.Cards {
		present[strings.ToLower(strings.TrimSpace(card.RiftboundID))] = struct{}{}
	}

	merged := make([]*domain.Card, 0, len(official.Cards)+len(overlayCards))
	merged = append(merged, official.Cards...)
	added := 0
	for _, card := range overlayCards {
		if card == nil {
			continue
		}
		normID := strings.ToLower(strings.TrimSpace(card.RiftboundID))
		if normID == "" {
			continue
		}
		if _, exists := present[normID]; exists {
			continue
		}
		present[normID] = struct{}{}
		merged = append(merged, card)
		added++
	}

	s.Logger.Info("merged overlay cards",
		"official", len(official.Cards),
		"overlay_fetched", len(overlayCards),
		"overlay_added", added,
	)
	if added == 0 {
		return official
	}
	return buildCandidateFromCards(merged, official.BuildID)
}

func truncateAlert(msg string) string {
	if len(msg) > 4000 {
		return msg[:4000] + "…"
	}
	return msg
}

func (s *Syncer) resolveCandidate(ctx context.Context, initialPage *Page) (*snapshotCandidate, error) {
	initial := s.transformPage(initialPage)
	if initial.isClean() || initial.hasConflict {
		// Clean renders publish immediately; conflicting duplicates fail loudly
		// inside Store.SyncSnapshot without retrying.
		return buildCandidateFromCards(initial.cards, initial.buildID), nil
	}

	s.Logger.Warn("upstream render has identical duplicate cards; attempting recovery",
		"unique", len(initial.uniqueByID),
		"expected", initial.expectedCards(),
		"duplicates", initial.identicalDups,
		"build_id", initial.buildID,
	)

	acc := newRenderAccumulator(initial)

	// 1. Fast secondary check against Next.js's independent _next/data cache entry.
	if initial.buildID != "" {
		if ndBody, err := s.Client.FetchNextData(ctx, initial.buildID); err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("fetch _next/data: %w", ctx.Err())
			}
			s.Logger.Warn("_next/data recovery fetch failed", "err", err)
		} else if ndPage, err := ParseNextData(ndBody, initial.buildID); err != nil {
			s.Logger.Warn("_next/data recovery parse failed", "err", err)
		} else {
			ndRender := s.transformPage(ndPage)
			if candidate := s.tryAcceptRecovery(acc, ndRender, "next_data", 0); candidate != nil {
				return candidate, nil
			}
		}
	}

	// 2. Retry HTML fetches across fresh ISR revalidations.
	retries := s.DuplicateRetries
	if retries == 0 {
		retries = defaultDuplicateRetries
	}
	if retries < 0 {
		retries = 0
	}
	retryDelay := s.DuplicateRetryDelay
	if retryDelay <= 0 {
		retryDelay = defaultDuplicateRetryDelay
	}

	for attempt := 1; attempt <= retries; attempt++ {
		if err := sleepWithContext(ctx, retryDelay); err != nil {
			return nil, fmt.Errorf("duplicate recovery interrupted: %w", err)
		}
		body, err := s.Client.Fetch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("fetch retry %d: %w", attempt, ctx.Err())
			}
			s.Logger.Warn("html recovery fetch failed", "attempt", attempt, "err", err)
			continue
		}
		page, err := ParsePage(body)
		if err != nil {
			s.Logger.Warn("html recovery parse failed", "attempt", attempt, "err", err)
			continue
		}
		render := s.transformPage(page)
		if candidate := s.tryAcceptRecovery(acc, render, "html_retry", attempt); candidate != nil {
			return candidate, nil
		}
	}

	// Unrecoverable: pass the latest render (including its duplicates) to
	// Store.SyncSnapshot so the sync fails loudly and preserves the prior
	// complete snapshot rather than deleting a dropped card.
	return buildCandidateFromCards(acc.latest.cards, acc.latest.buildID), nil
}

type renderAccumulator struct {
	buildID       string
	expectedCards int
	mergedByID    map[string]*domain.Card
	mergedOrder   []string
	unionValid    bool
	latest        *renderedPage
}

func newRenderAccumulator(first *renderedPage) *renderAccumulator {
	acc := &renderAccumulator{
		latest: first,
	}
	acc.reset(first)
	return acc
}

func (a *renderAccumulator) reset(r *renderedPage) {
	a.buildID = r.buildID
	a.expectedCards = r.expectedCards()
	a.mergedByID = make(map[string]*domain.Card, r.expectedCards())
	a.mergedOrder = make([]string, 0, r.expectedCards())
	for _, id := range r.uniqueOrder {
		a.mergedByID[id] = r.uniqueByID[id]
		a.mergedOrder = append(a.mergedOrder, id)
	}
	a.unionValid = !r.hasConflict
	a.latest = r
}

func (a *renderAccumulator) mergedCards() []*domain.Card {
	out := make([]*domain.Card, 0, len(a.mergedOrder))
	for _, id := range a.mergedOrder {
		out = append(out, a.mergedByID[id])
	}
	return out
}

func (s *Syncer) tryAcceptRecovery(acc *renderAccumulator, r *renderedPage, source string, attempt int) *snapshotCandidate {
	if r.isClean() {
		s.Logger.Info("recovered clean upstream render",
			"source", source,
			"attempt", attempt,
			"cards", len(r.cards),
			"build_id", r.buildID,
		)
		return buildCandidateFromCards(r.cards, r.buildID)
	}
	if r.hasConflict {
		s.Logger.Warn("recovery render had conflicting duplicate cards", "source", source, "attempt", attempt)
		acc.latest = r
		return nil
	}
	if r.buildID != acc.buildID || r.expectedCards() != acc.expectedCards {
		s.Logger.Info("upstream build or card count changed during recovery; resetting accumulator",
			"source", source,
			"attempt", attempt,
			"prev_build", acc.buildID,
			"new_build", r.buildID,
			"prev_expected", acc.expectedCards,
			"new_expected", r.expectedCards(),
		)
		acc.reset(r)
		return nil
	}

	acc.latest = r
	if !acc.unionValid {
		return nil
	}
	for _, id := range r.uniqueOrder {
		card := r.uniqueByID[id]
		if existing, exists := acc.mergedByID[id]; exists {
			if !reflect.DeepEqual(existing, card) {
				s.Logger.Warn("field conflict across recovery renders; disabling union",
					"source", source,
					"attempt", attempt,
					"riftbound_id", card.RiftboundID,
				)
				acc.unionValid = false
				return nil
			}
			continue
		}
		acc.mergedByID[id] = card
		acc.mergedOrder = append(acc.mergedOrder, id)
	}
	if len(acc.mergedByID) > acc.expectedCards {
		s.Logger.Warn("union exceeded expected card count; disabling union",
			"source", source,
			"attempt", attempt,
			"merged", len(acc.mergedByID),
			"expected", acc.expectedCards,
		)
		acc.unionValid = false
		return nil
	}
	if len(acc.mergedByID) == acc.expectedCards {
		s.Logger.Info("reconciled upstream pagination duplicates across renders",
			"source", source,
			"attempt", attempt,
			"cards", len(acc.mergedByID),
			"build_id", acc.buildID,
		)
		return buildCandidateFromCards(acc.mergedCards(), acc.buildID)
	}
	return nil
}

func (s *Syncer) transformPage(page *Page) *renderedPage {
	r := &renderedPage{
		buildID:     page.BuildID,
		cards:       make([]*domain.Card, 0, len(page.CardJSONs)),
		uniqueByID:  make(map[string]*domain.Card, len(page.CardJSONs)),
		uniqueOrder: make([]string, 0, len(page.CardJSONs)),
	}
	for i, raw := range page.CardJSONs {
		card, err := TransformCard(raw, page.CollectorMaxBySet)
		if err != nil {
			s.Logger.Warn("skip malformed card", "index", i, "err", err)
			continue
		}
		r.cards = append(r.cards, card)

		normID := strings.ToLower(strings.TrimSpace(card.RiftboundID))
		if prev, exists := r.uniqueByID[normID]; exists {
			if reflect.DeepEqual(prev, card) {
				r.identicalDups++
			} else {
				r.hasConflict = true
			}
		} else {
			r.uniqueByID[normID] = card
			r.uniqueOrder = append(r.uniqueOrder, normID)
		}
	}
	return r
}

func buildCandidateFromCards(cards []*domain.Card, buildID string) *snapshotCandidate {
	candidate := &snapshotCandidate{
		Cards:     cards,
		CardCount: len(cards),
		BuildID:   buildID,
	}
	setsByID := make(map[string]*domain.Set)
	for _, card := range cards {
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
