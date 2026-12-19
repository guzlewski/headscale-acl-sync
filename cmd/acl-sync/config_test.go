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
		"OIDC_ISSUER":            "https://sso.example.com/application/o/headscale/",
		"ACCESS_GROUP":           "headscale",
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
		issuer:         "https://sso.example.com/application/o/headscale",
		prefix:         "headscale-",
		accessGroup:    "headscale",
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
		"OIDC_ISSUER":   "https://sso.example.com",
		"GROUP_PREFIX":  "vpn-",
		"ACCESS_GROUP":  "vpn",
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
		issuer:         "https://sso.example.com",
		prefix:         "vpn-",
		accessGroup:    "vpn",
		interval:       time.Minute,
		dryRun:         true,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("config %+v\nwant %+v", cfg, want)
	}
}

func TestLoadConfigValidatesValues(t *testing.T) {
	tests := []struct{ key, value, wantErr string }{
		{"AUTHENTIK_URL", "", "AUTHENTIK_URL: is required"},
		{"HEADSCALE_URL", "", "HEADSCALE_URL: is required"},
		{"AUTHENTIK_URL", "ftp://auth", "must start with http:// or https://"},
		{"AUTHENTIK_URL", "authentik:9000", "must start with http:// or https://"},
		{"HEADSCALE_URL", "http://", "has no host"},
		{"HEADSCALE_URL", "http://user:pass@headscale", "credentials belong in the secret files"},
		{"AUTHENTIK_URL", "http://authentik?token=x", "AUTHENTIK_URL: must not have a query or a fragment"},
		{"OIDC_ISSUER", "https://sso.test/#frag", "OIDC_ISSUER: must not have a query or a fragment"},
		{"HEADSCALE_URL", "http://headscale:port", "HEADSCALE_URL: is not a valid URL"},
		{"AUTHENTIK_TOKEN_FILE", "/nonexistent", "AUTHENTIK_TOKEN_FILE: open /nonexistent"},
		{"HEADSCALE_API_KEY_FILE", "/nonexistent", "HEADSCALE_API_KEY_FILE: open /nonexistent"},
		{"SYNC_INTERVAL", "5", "is not a duration of at least 30s"},
		{"SYNC_INTERVAL", "29s", "is not a duration of at least 30s"},
		{"SYNC_INTERVAL", "30s", ""},
		{"DRY_RUN", "yes", `DRY_RUN: "yes" is not a boolean`},
		{"OIDC_ISSUER", "", "OIDC_ISSUER: is required"},
		{"ACCESS_GROUP", "", "ACCESS_GROUP: is required"},
		{"OIDC_ISSUER", "sso.example.com", "must start with http:// or https://"},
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

func TestLoadConfigKeepsCredentialsOutOfErrors(t *testing.T) {
	for _, raw := range []string{
		"ftp://admin:s3cret@auth",
		"https://admin:s3cret@auth:port",
		"https://admin:s3cr%zz@auth",
		"admin:s3cret@auth",
		"https://admin:s3cret@/",
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := loadConfig(testEnv(t, map[string]string{"AUTHENTIK_URL": raw, "HEADSCALE_URL": raw, "OIDC_ISSUER": raw}))

			if err == nil || strings.Contains(err.Error(), "s3cr") {
				t.Errorf("error %v, want one without the password", err)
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
	tests := []struct{ name, content, want, wantErr string }{
		{"trailing newline", "token\n", "token", ""},
		{"surrounding spaces", "  token \r\n", "token", ""},
		{"empty", "", "", "is empty"},
		{"only whitespace", " \n", "", "is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readSecret(writeFile(t, "secret", tt.content))

			if got != tt.want || !errorContains(err, tt.wantErr) {
				t.Errorf("readSecret() = %q, %v; want %q, error containing %q", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
