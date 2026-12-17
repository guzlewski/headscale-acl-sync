package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultInterval = 5 * time.Minute
	minInterval     = 30 * time.Second
)

var discordHosts = []string{"discord.com", "discordapp.com", "canary.discord.com", "ptb.discord.com"}

type config struct {
	authentikURL      *url.URL
	headscaleURL      *url.URL
	authentikToken    string
	headscaleKey      string
	prefix            string
	accessGroup       string
	discordWebhookURL string
	interval          time.Duration
	dryRun            bool
}

func loadConfig(getenv func(string) string) (config, error) {
	env := func(key, fallback string) string { return cmp.Or(getenv(key), fallback) }
	var cfg config
	var err error
	var errs []error

	if cfg.authentikURL, err = parseBaseURL(getenv("AUTHENTIK_URL")); err != nil {
		errs = append(errs, fmt.Errorf("AUTHENTIK_URL: %w", err))
	}
	if cfg.headscaleURL, err = parseBaseURL(getenv("HEADSCALE_URL")); err != nil {
		errs = append(errs, fmt.Errorf("HEADSCALE_URL: %w", err))
	}
	if cfg.authentikToken, err = readSecret(env("AUTHENTIK_TOKEN_FILE", "/run/secrets/acl_sync_authentik_token")); err != nil {
		errs = append(errs, fmt.Errorf("AUTHENTIK_TOKEN_FILE: %w", err))
	}
	if cfg.headscaleKey, err = readSecret(env("HEADSCALE_API_KEY_FILE", "/run/secrets/acl_sync_headscale_api_key")); err != nil {
		errs = append(errs, fmt.Errorf("HEADSCALE_API_KEY_FILE: %w", err))
	}
	if cfg.interval, err = parseInterval(getenv("SYNC_INTERVAL")); err != nil {
		errs = append(errs, err)
	}
	dryRun := env("DRY_RUN", "false")
	if cfg.dryRun, err = strconv.ParseBool(dryRun); err != nil {
		errs = append(errs, fmt.Errorf("DRY_RUN: %q is not a boolean", dryRun))
	}
	if path := getenv("DISCORD_WEBHOOK_URL_FILE"); path != "" {
		if cfg.discordWebhookURL, err = readWebhookURL(path); err != nil {
			errs = append(errs, fmt.Errorf("DISCORD_WEBHOOK_URL_FILE: %w", err))
		}
	}
	cfg.prefix = env("GROUP_PREFIX", "headscale-")
	cfg.accessGroup = getenv("ACCESS_GROUP")
	return cfg, errors.Join(errs...)
}

// parseInterval is separate from loadConfig: the healthcheck needs the interval without the rest of
// the config.
func parseInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultInterval, nil
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval < minInterval {
		return 0, fmt.Errorf("SYNC_INTERVAL: %q is not a duration of at least %v", raw, minInterval)
	}
	return interval, nil
}

func parseBaseURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("is required")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, err
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, fmt.Errorf("%q must start with http:// or https://", raw)
	case u.Host == "":
		return nil, fmt.Errorf("%q has no host", raw)
	case u.User != nil:
		return nil, errors.New("credentials belong in the secret files, not in the URL")
	}
	return u, nil
}

func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the path is the operator's configuration
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return secret, nil
}

// readWebhookURL never puts the URL in an error: its token lets anyone post.
func readWebhookURL(path string) (string, error) {
	raw, err := readSecret(path)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !slices.Contains(discordHosts, u.Host) ||
		!strings.HasPrefix(u.Path, "/api/webhooks/") {
		return "", fmt.Errorf("%s doesn't contain a Discord webhook URL, such as https://discord.com/api/webhooks/ID/TOKEN", path)
	}
	return raw, nil
}
