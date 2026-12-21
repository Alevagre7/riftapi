package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestParseScheduleTime(t *testing.T) {
	tests := []struct {
		input      string
		wantHour   int
		wantMinute int
		wantErr    bool
	}{
		{"00:00", 0, 0, false},
		{"03:00", 3, 0, false},
		{"23:59", 23, 59, false},
		{"3:00", 0, 0, true},
		{"24:00", 0, 0, true},
		{"12:60", 0, 0, true},
		{"abc", 0, 0, true},
		{"12:30:00", 0, 0, true},
	}
	for _, tc := range tests {
		h, m, err := parseScheduleTime(tc.input)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parseScheduleTime(%q) succeeded, want error", tc.input)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseScheduleTime(%q) unexpected err: %v", tc.input, err)
		}
		if h != tc.wantHour || m != tc.wantMinute {
			t.Errorf("parseScheduleTime(%q) = (%d, %d), want (%d, %d)", tc.input, h, m, tc.wantHour, tc.wantMinute)
		}
	}
}

func TestLoadScheduleLocation(t *testing.T) {
	loc, err := loadScheduleLocation("")
	if err != nil || loc != time.UTC {
		t.Fatalf("empty TZ = (%v, %v), want UTC", loc, err)
	}
	madrid, err := loadScheduleLocation("Europe/Madrid")
	if err != nil || madrid.String() != "Europe/Madrid" {
		t.Fatalf("Europe/Madrid = (%v, %v), want Europe/Madrid", madrid, err)
	}
	if _, err := loadScheduleLocation("Not/A_Zone"); err == nil {
		t.Fatal("invalid TZ succeeded, want error")
	}
}

func TestNextRunTime_SameDayAndNextDay(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 6, 15, 1, 30, 0, 0, loc)
	got := nextRunTime(now, 3, 0, loc)
	want := time.Date(2026, 6, 15, 3, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("before run time: got %v, want %v", got, want)
	}

	atRun := time.Date(2026, 6, 15, 3, 0, 0, 0, loc)
	gotNext := nextRunTime(atRun, 3, 0, loc)
	wantNext := time.Date(2026, 6, 16, 3, 0, 0, 0, loc)
	if !gotNext.Equal(wantNext) {
		t.Fatalf("at run time: got %v, want %v", gotNext, wantNext)
	}
}

func TestNextRunTime_DSTTransitions(t *testing.T) {
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatalf("LoadLocation(Europe/Madrid): %v", err)
	}

	// Spring forward in Europe/Madrid (2026-03-29: 02:00 CET -> 03:00 CEST).
	// From 03:00 CET on Saturday to 03:00 CEST on Sunday is 23 elapsed hours.
	satSpring := time.Date(2026, 3, 28, 3, 0, 0, 0, madrid)
	sunSpring := nextRunTime(satSpring, 3, 0, madrid)
	if sunSpring.Hour() != 3 || sunSpring.Minute() != 0 {
		t.Fatalf("spring forward wall clock = %v, want 03:00", sunSpring)
	}
	if delta := sunSpring.Sub(satSpring); delta != 23*time.Hour {
		t.Fatalf("spring forward elapsed = %v, want 23h", delta)
	}

	// Fall back in Europe/Madrid (2026-10-25: 03:00 CEST -> 02:00 CET).
	// From 03:00 CEST on Saturday to 03:00 CET on Sunday is 25 elapsed hours.
	satFall := time.Date(2026, 10, 24, 3, 0, 0, 0, madrid)
	sunFall := nextRunTime(satFall, 3, 0, madrid)
	if sunFall.Hour() != 3 || sunFall.Minute() != 0 {
		t.Fatalf("fall back wall clock = %v, want 03:00", sunFall)
	}
	if delta := sunFall.Sub(satFall); delta != 25*time.Hour {
		t.Fatalf("fall back elapsed = %v, want 25h", delta)
	}
}

func TestHeartbeat_WriteAndCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler-alive")
	now := time.Now().UTC().Truncate(time.Second)

	if err := checkHeartbeat(path, now, 120*time.Second); err == nil {
		t.Fatal("missing heartbeat passed check")
	}

	if err := writeHeartbeat(path, now); err != nil {
		t.Fatalf("writeHeartbeat: %v", err)
	}
	if err := checkHeartbeat(path, now.Add(119*time.Second), 120*time.Second); err != nil {
		t.Fatalf("fresh heartbeat failed check: %v", err)
	}
	if err := checkHeartbeat(path, now.Add(120*time.Second), 120*time.Second); err == nil {
		t.Fatal("120s-old heartbeat passed check, want failure")
	}
	if err := checkHeartbeat(path, now.Add(150*time.Second), 120*time.Second); err == nil {
		t.Fatal("stale heartbeat passed check")
	}
}
