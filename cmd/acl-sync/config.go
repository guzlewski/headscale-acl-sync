package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultInterval = 5 * time.Minute
	minInterval     = 30 * time.Second
)

type config struct {
	authentikURL   *url.URL
	headscaleURL   *url.URL
	authentikToken string
	headscaleKey   string
	issuer         string
	prefix         string
	accessGroup    string
	interval       time.Duration
	dryRun         bool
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
	if cfg.issuer, err = parseIssuer(getenv("OIDC_ISSUER")); err != nil {
		errs = append(errs, fmt.Errorf("OIDC_ISSUER: %w", err))
	}
	if cfg.authentikToken, err = readSecret(env("AUTHENTIK_TOKEN_FILE", "/run/secrets/acl_sync_authentik_token")); err != nil {
		errs = append(errs, fmt.Errorf("AUTHENTIK_TOKEN_FILE: %w", err))
	}
	if cfg.headscaleKey, err = readSecret(env("HEADSCALE_API_KEY_FILE", "/run/secrets/acl_sync_headscale_api_key")); err != nil {
		errs = append(errs, fmt.Errorf("HEADSCALE_API_KEY_FILE: %w", err))
	}
	if cfg.interval, err = parseInterval(getenv("SYNC_INTERVAL")); err != nil {
		errs = append(errs, fmt.Errorf("SYNC_INTERVAL: %w", err))
	}
	if cfg.dryRun, err = parseBool(getenv("DRY_RUN")); err != nil {
		errs = append(errs, fmt.Errorf("DRY_RUN: %w", err))
	}
	if cfg.accessGroup = getenv("ACCESS_GROUP"); cfg.accessGroup == "" {
		errs = append(errs, errors.New("ACCESS_GROUP: is required"))
	}
	cfg.prefix = env("GROUP_PREFIX", "headscale-")
	return cfg, errors.Join(errs...)
}

func parseInterval(raw string) (time.Duration, error) {
	if raw == "" {
		return defaultInterval, nil
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval < minInterval {
		return 0, fmt.Errorf("%q is not a duration of at least %v", raw, minInterval)
	}
	return interval, nil
}

func parseBool(raw string) (bool, error) {
	b, err := strconv.ParseBool(cmp.Or(raw, "false"))
	if err != nil {
		return false, fmt.Errorf("%q is not a boolean", raw)
	}
	return b, nil
}

// parseBaseURL never repeats the value in its errors: a rejected URL may hold credentials.
func parseBaseURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("is required")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, errors.New("is not a valid URL")
	case u.User != nil:
		return nil, errors.New("credentials belong in the secret files, not in the URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("must start with http:// or https://")
	case u.Host == "":
		return nil, errors.New("has no host")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return nil, errors.New("must not have a query or a fragment")
	}
	return u, nil
}

// parseIssuer drops the trailing slash, as Headscale does when it builds provider IDs.
func parseIssuer(raw string) (string, error) {
	u, err := parseBaseURL(raw)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(u.String(), "/"), nil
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
