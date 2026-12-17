package main

import (
	"maps"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testEnv(t *testing.T, overrides map[string]string) func(string) string {
	t.Helper()
	env := map[string]string{
		"AUTHENTIK_URL":          "http://authentik:9000",
		"HEADSCALE_URL":          "http://headscale:8080",
		"AUTHENTIK_TOKEN_FILE":   writeFile(t, "authentik_token", "ak-token\n"),
		"HEADSCALE_API_KEY_FILE": writeFile(t, "headscale_api_key", "hs-key"),
	}
	maps.Copy(env, overrides)
	return func(key string) string { return env[key] }
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(testEnv(t, nil))
	if err != nil {
		t.Fatal(err)
	}

	want := config{
		authentikURL:   mustParseURL(t, "http://authentik:9000"),
		headscaleURL:   mustParseURL(t, "http://headscale:8080"),
		authentikToken: "ak-token",
		headscaleKey:   "hs-key",
		prefix:         "headscale-",
		interval:       defaultInterval,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("config %+v\nwant %+v", cfg, want)
	}
}

func TestLoadConfigFromTheEnvironment(t *testing.T) {
	cfg, err := loadConfig(testEnv(t, map[string]string{
		"AUTHENTIK_URL": "https://auth.example.com/sub",
		"HEADSCALE_URL": "https://hs.example.com",
		"GROUP_PREFIX":  "vpn-",
		"SYNC_INTERVAL": "1m",
		"DRY_RUN":       "1",
	}))
	if err != nil {
		t.Fatal(err)
	}

	want := config{
		authentikURL:   mustParseURL(t, "https://auth.example.com/sub"),
		headscaleURL:   mustParseURL(t, "https://hs.example.com"),
		authentikToken: "ak-token",
		headscaleKey:   "hs-key",
		prefix:         "vpn-",
		interval:       time.Minute,
		dryRun:         true,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("config %+v\nwant %+v", cfg, want)
	}
}

func TestLoadConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct{ key, value, wantErr string }{
		{"AUTHENTIK_URL", "", "AUTHENTIK_URL: is required"},
		{"HEADSCALE_URL", "", "HEADSCALE_URL: is required"},
		{"AUTHENTIK_URL", "ftp://auth", "must start with http:// or https://"},
		{"AUTHENTIK_URL", "authentik:9000", "must start with http:// or https://"},
		{"HEADSCALE_URL", "http://", "has no host"},
		{"HEADSCALE_URL", "http://user:pass@headscale", "credentials belong in the secret files"},
		{"AUTHENTIK_TOKEN_FILE", "/nonexistent", "no such file"},
		{"SYNC_INTERVAL", "5", "is not a duration of at least 30s"},
		{"SYNC_INTERVAL", "10s", "is not a duration of at least 30s"},
		{"DRY_RUN", "yes", `DRY_RUN: "yes" is not a boolean`},
	}
	for _, tt := range tests {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			_, err := loadConfig(testEnv(t, map[string]string{tt.key: tt.value}))

			if !errorContains(err, tt.wantErr) {
				t.Errorf("error %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigReportsEveryError(t *testing.T) {
	_, err := loadConfig(testEnv(t, map[string]string{"DRY_RUN": "x", "SYNC_INTERVAL": "x"}))

	if err == nil || !strings.Contains(err.Error(), "DRY_RUN") || !strings.Contains(err.Error(), "SYNC_INTERVAL") {
		t.Errorf("error %v, want both DRY_RUN and SYNC_INTERVAL", err)
	}
}

func TestReadSecret(t *testing.T) {
	tests := []struct{ content, want, wantErr string }{
		{"token\n", "token", ""},
		{"  token \r\n", "token", ""},
		{"", "", "is empty"},
		{" \n", "", "is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.content, func(t *testing.T) {
			got, err := readSecret(writeFile(t, "secret", tt.content))

			if got != tt.want || !errorContains(err, tt.wantErr) {
				t.Errorf("readSecret() = %q, %v; want %q, error containing %q", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
