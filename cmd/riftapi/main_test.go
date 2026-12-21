package main

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xalevagre7/riftapi/internal/config"
	"github.com/xalevagre7/riftapi/internal/store/storetest"
)

func testConfigFromServer(t *testing.T, rawURL string) *config.Config {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse URL %q: %v", rawURL, err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host:port %q: %v", u.Host, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port %q: %v", portStr, err)
	}
	return &config.Config{
		APIBind: host,
		APIPort: port,
	}
}

func TestHealthcheckURL(t *testing.T) {
	for _, tc := range []struct {
		bind string
		port int
		want string
	}{
		{"", 8080, "http://127.0.0.1:8080/health"},
		{"0.0.0.0", 9090, "http://127.0.0.1:9090/health"},
		{"::", 8080, "http://127.0.0.1:8080/health"},
		{"127.0.0.1", 18080, "http://127.0.0.1:18080/health"},
		{"::1", 8081, "http://[::1]:8081/health"},
	} {
		got := healthcheckURL(&config.Config{APIBind: tc.bind, APIPort: tc.port})
		if got != tc.want {
			t.Errorf("healthcheckURL(%q, %d) = %q, want %q", tc.bind, tc.port, got, tc.want)
		}
	}
}

func TestRunHealthcheck_OK(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("path = %q, want /health", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	if err := runHealthcheck(testConfigFromServer(t, ts.URL)); err != nil {
		t.Fatalf("runHealthcheck(200) returned error: %v", err)
	}
}

func TestRunHealthcheck_503DegradedOrError(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"degraded", `{"status":"degraded","degraded":true}`},
		{"error", `{"status":"error","degraded":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()

			err := runHealthcheck(testConfigFromServer(t, ts.URL))
			if err == nil {
				t.Fatalf("runHealthcheck(503 %s) succeeded, want error", tc.name)
			}
			if !strings.Contains(err.Error(), "503") {
				t.Errorf("error = %q, want status 503", err.Error())
			}
		})
	}
}

func TestRunHealthcheck_Unreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	if err := runHealthcheck(testConfigFromServer(t, "http://"+addr)); err == nil {
		t.Fatal("runHealthcheck(unreachable) succeeded, want error")
	}
}

func TestNewHTTPServer_Wiring(t *testing.T) {
	st, _ := storetest.NewStore(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{
		APIBind:          "127.0.0.1",
		APIPort:          18080,
		SyncMinCardCount: 1,
	}

	srv := newHTTPServer(cfg, st, logger)
	if srv.Addr != "127.0.0.1:18080" {
		t.Errorf("Addr = %q, want 127.0.0.1:18080", srv.Addr)
	}
	if srv.Handler == nil {
		t.Fatal("Handler is nil")
	}
	if srv.ReadHeaderTimeout != 5*time.Second || srv.ReadTimeout != 15*time.Second ||
		srv.WriteTimeout != 30*time.Second || srv.IdleTimeout != 60*time.Second {
		t.Errorf("unexpected timeouts: header=%v read=%v write=%v idle=%v",
			srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}

	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rr.Code != http.StatusOK {
		t.Errorf("GET /health status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
}
