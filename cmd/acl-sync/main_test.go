package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHealthcheck(t *testing.T) {
	tests := []struct {
		name     string
		age      time.Duration // of the heartbeat; 0 means there is none
		interval string
		wantErr  string
	}{
		{"no sync yet", 0, "", "no successful sync yet"},
		{"recent sync", time.Minute, "", ""},
		{"sync within three intervals", 14 * time.Minute, "", ""},
		{"sync older than three intervals", 16 * time.Minute, "", "last successful sync was 16m0s ago"},
		{"custom interval", 4 * time.Minute, "1m", "last successful sync was 4m0s ago"},
		{"invalid interval", time.Minute, "x", "SYNC_INTERVAL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "heartbeat")
			if tt.age > 0 {
				touched := time.Now().Add(-tt.age)
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, touched, touched); err != nil {
					t.Fatal(err)
				}
			}
			getenv := func(string) string { return tt.interval }

			err := healthcheck(path, getenv)

			if !errorContains(err, tt.wantErr) {
				t.Errorf("error %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestSyncOnceTouchesTheHeartbeatOnlyAfterASuccessfulSync(t *testing.T) {
	for _, tt := range []struct {
		name          string
		policy        string
		wantHeartbeat bool
	}{
		{"sync succeeds", `{}`, true},
		{"sync fails", ``, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			heartbeat := filepath.Join(t.TempDir(), "heartbeat")
			s, _ := newTestSyncer(&fakeAuthentik{}, &fakeHeadscale{policy: tt.policy})

			if ok := syncOnce(t.Context(), s, heartbeat); ok != tt.wantHeartbeat {
				t.Errorf("syncOnce returned %v, want %v", ok, tt.wantHeartbeat)
			}

			if _, err := os.Stat(heartbeat); (err == nil) != tt.wantHeartbeat {
				t.Errorf("heartbeat written: %v, want %v", err == nil, tt.wantHeartbeat)
			}
		})
	}
}

func TestWaitRetriesQuicklyOnlyUntilTheFirstSuccess(t *testing.T) {
	for _, tt := range []struct {
		interval time.Duration
		synced   bool
		want     time.Duration
	}{
		{time.Hour, false, startupRetry},
		{time.Hour, true, time.Hour},
	} {
		if got := wait(tt.interval, tt.synced); got != tt.want {
			t.Errorf("wait(%v, %v) = %v, want %v", tt.interval, tt.synced, got, tt.want)
		}
	}
}
