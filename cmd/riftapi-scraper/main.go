// riftapi-scraper pulls the latest card gallery from playriftbound.com,
// transforms it into the card data shape, and writes a fresh SQLite snapshot.
//
// Modes:
//   - default (no flags): one-shot sync, exits non-zero on failure.
//   - --schedule HH:MM:  daily wall-clock scheduler in TZ (default UTC),
//     writes /tmp/scheduler-alive heartbeat on startup and every 30s.
//   - --healthcheck:     exits 0 iff /tmp/scheduler-alive is < 120s old.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/xalevagre7/riftapi/internal/config"
	"github.com/xalevagre7/riftapi/internal/health"
	"github.com/xalevagre7/riftapi/internal/scrape"
	"github.com/xalevagre7/riftapi/internal/store"
)

const (
	heartbeatPath     = "/tmp/scheduler-alive"
	heartbeatInterval = 30 * time.Second
	heartbeatMaxAge   = 120 * time.Second
	singleRunTimeout  = 5 * time.Minute
)

func main() {
	var (
		scheduleFlag    string
		healthcheckFlag bool
	)
	flag.StringVar(&scheduleFlag, "schedule", "", "daily wall-clock run time HH:MM in TZ (default UTC)")
	flag.BoolVar(&healthcheckFlag, "healthcheck", false, "exit 0 iff scheduler heartbeat file is fresh (<120s)")
	flag.Parse()

	if healthcheckFlag {
		if err := checkHeartbeat(heartbeatPath, time.Now(), heartbeatMaxAge); err != nil {
			slog.Error("scheduler healthcheck failed", "err", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "err", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: cfg.SlogLevel(),
	}))
	slog.SetDefault(logger)

	if err := cfg.Validate(); err != nil {
		logger.Error("config invalid", "err", err)
		os.Exit(1)
	}

	if strings.TrimSpace(scheduleFlag) != "" {
		if err := runScheduler(cfg, logger, strings.TrimSpace(scheduleFlag)); err != nil {
			logger.Error("scheduler exited with error", "err", err)
			os.Exit(1)
		}
		return
	}

	// Default one-shot mode.
	if !cfg.SyncEnabled {
		logger.Info("riftapi-scraper: SyncEnabled=false, exiting without changes")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), singleRunTimeout)
	defer cancel()
	if err := runOnce(ctx, cfg, logger); err != nil {
		logger.Error("riftapi-scraper failed", "err", err)
		os.Exit(1)
	}
	logger.Info("riftapi-scraper: done")
}

func runOnce(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	st, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return fmt.Errorf("store.Open: %w", err)
	}
	defer func() { _ = st.Close() }()

	syn := buildSyncer(st, cfg, logger)
	return syn.Run(ctx)
}

func buildSyncer(st *store.Store, cfg *config.Config, logger *slog.Logger) *scrape.Syncer {
	client := scrape.NewClient(scrape.ClientConfig{
		BaseURL:    "https://playriftbound.com",
		UserAgent:  cfg.ScrapeUserAgent,
		Timeout:    cfg.ScrapeTimeout,
		MaxRetries: cfg.ScrapeMaxRetries,
	})
	alert := health.NewSender(health.SenderConfig{
		Enabled:     cfg.TelegramAlertsEnabled,
		BotToken:    cfg.TelegramBotToken,
		AdminChatID: cfg.TelegramAdminChatID,
	})
	var overlay scrape.OverlaySource
	if cfg.PiltoverEnabled {
		overlay = scrape.NewPiltoverClient(scrape.PiltoverClientConfig{
			BaseURL:    cfg.PiltoverBaseURL,
			UserAgent:  cfg.ScrapeUserAgent,
			Timeout:    cfg.ScrapeTimeout,
			MaxRetries: cfg.ScrapeMaxRetries,
			MaxPages:   cfg.PiltoverMaxPages,
			PageDelay:  cfg.PiltoverPageDelay,
		})
	}
	return &scrape.Syncer{
		Store:    st,
		Client:   client,
		Overlay:  overlay,
		Alert:    alert,
		Logger:   logger,
		MinCount: cfg.SyncMinCardCount,
		Required: cfg.SyncRequiredIDs,
	}
}

func runScheduler(cfg *config.Config, logger *slog.Logger, schedule string) error {
	hour, minute, err := parseScheduleTime(schedule)
	if err != nil {
		return err
	}
	loc, err := loadScheduleLocation(os.Getenv("TZ"))
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Write heartbeat immediately on startup (best effort).
	if err := writeHeartbeat(heartbeatPath, time.Now()); err != nil {
		logger.Warn("initial heartbeat write failed", "err", err)
	}

	hbTicker := time.NewTicker(heartbeatInterval)
	defer hbTicker.Stop()

	if !cfg.SyncEnabled {
		logger.Info("scheduler running with SyncEnabled=false; heartbeat active, sync skipped",
			"schedule", schedule, "tz", loc.String())
		for {
			select {
			case <-ctx.Done():
				logger.Info("scheduler shutting down")
				return nil
			case now := <-hbTicker.C:
				if err := writeHeartbeat(heartbeatPath, now); err != nil {
					logger.Warn("heartbeat write failed", "err", err)
				}
			}
		}
	}

	st, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return fmt.Errorf("store.Open: %w", err)
	}
	defer func() { _ = st.Close() }()
	syn := buildSyncer(st, cfg, logger)

	for {
		now := time.Now()
		next := nextRunTime(now, hour, minute, loc)
		wait := next.Sub(now)
		logger.Info("next scheduled sync", "at", next.Format(time.RFC3339), "in", wait.Round(time.Second).String(), "tz", loc.String())

		timer := time.NewTimer(wait)
		triggered := false
		for !triggered {
			select {
			case <-ctx.Done():
				stopTimer(timer)
				logger.Info("scheduler shutting down")
				return nil
			case tick := <-hbTicker.C:
				if err := writeHeartbeat(heartbeatPath, tick); err != nil {
					logger.Warn("heartbeat write failed", "err", err)
				}
			case <-timer.C:
				triggered = true
			}
		}

		// Run sync in a cancellable timeout; single-run failures are non-fatal.
		runCtx, cancel := context.WithTimeout(ctx, singleRunTimeout)
		if err := syn.Run(runCtx); err != nil {
			logger.Error("scheduled sync failed (daemon remains alive)", "err", err)
		}
		cancel()

		if err := writeHeartbeat(heartbeatPath, time.Now()); err != nil {
			logger.Warn("heartbeat write failed after sync", "err", err)
		}
		if ctx.Err() != nil {
			logger.Info("scheduler shutting down")
			return nil
		}
	}
}

func stopTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

func parseScheduleTime(s string) (hour, minute int, err error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 || len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, 0, fmt.Errorf("invalid --schedule %q: want HH:MM (24-hour)", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, 0, fmt.Errorf("invalid --schedule hour in %q: want 00-23", s)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("invalid --schedule minute in %q: want 00-59", s)
	}
	return h, m, nil
}

func loadScheduleLocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("load TZ %q: %w", tz, err)
	}
	return loc, nil
}

// nextRunTime computes the next wall-clock occurrence of hour:minute in loc
// strictly after now. Building the candidate via time.Date in loc handles DST
// transitions (23h spring-forward and 25h fall-back days) cleanly.
func nextRunTime(now time.Time, hour, minute int, loc *time.Location) time.Time {
	local := now.In(loc)
	candidate := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !candidate.After(local) {
		candidate = time.Date(local.Year(), local.Month(), local.Day()+1, hour, minute, 0, 0, loc)
	}
	return candidate
}

func writeHeartbeat(path string, now time.Time) error {
	if err := os.WriteFile(path, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return err
	}
	return os.Chtimes(path, now, now)
}

func checkHeartbeat(path string, now time.Time, maxAge time.Duration) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %s: %w", path, err)
	}
	age := now.Sub(info.ModTime())
	if age >= maxAge {
		return fmt.Errorf("heartbeat %s is stale (%s >= %s)", path, age.Round(time.Second), maxAge)
	}
	return nil
}
