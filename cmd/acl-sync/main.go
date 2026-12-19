// Command acl-sync syncs Headscale policy groups from Authentik groups, and expires the devices and
// pre-auth keys of users outside the access group.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/guzlewski/headscale-acl-sync/internal/authentik"
	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

// heartbeatFile is on /dev/shm, a per-container tmpfs that stays writable in a read-only container.
const heartbeatFile = "/dev/shm/acl-sync.healthy"

const staleAfterIntervals = 3

// revision is the commit that the image was built from, set at link time.
var revision string

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := healthcheck(heartbeatFile, os.Getenv); err != nil {
			fmt.Fprintln(os.Stderr, "unhealthy:", err)
			os.Exit(1)
		}
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	log.Info("started", "revision", revision, "authentik", cfg.authentikURL, "headscale", cfg.headscaleURL, "oidc_issuer", cfg.issuer,
		"prefix", cfg.prefix, "access_group", cfg.accessGroup, "interval", cfg.interval, "dry_run", cfg.dryRun)

	s := &syncer{
		authentik:   authentik.New(cfg.authentikURL, cfg.authentikToken),
		headscale:   headscale.New(cfg.headscaleURL, cfg.headscaleKey),
		issuer:      cfg.issuer,
		prefix:      cfg.prefix,
		accessGroup: cfg.accessGroup,
		dryRun:      cfg.dryRun,
		log:         log,
	}
	synced := false
	for {
		ok := syncOnce(context.Background(), s, heartbeatFile)
		synced = synced || ok
		time.Sleep(wait(cfg.interval, synced))
	}
}

// startupRetry is how soon to retry until a first sync has succeeded: Authentik or Headscale may still
// be starting, and a long interval shouldn't leave the tailnet unsynced meanwhile.
const startupRetry = 30 * time.Second

func wait(interval time.Duration, synced bool) time.Duration {
	if synced {
		return interval
	}
	return startupRetry
}

func syncOnce(ctx context.Context, s *syncer, heartbeat string) bool {
	if err := s.sync(ctx); err != nil {
		s.log.Error("sync failed", "err", err)
		return false
	}
	if err := os.WriteFile(heartbeat, []byte("ok\n"), 0o600); err != nil {
		s.log.Error("writing heartbeat", "err", err)
	}
	return true
}

func healthcheck(path string, getenv func(string) string) error {
	interval, err := parseInterval(getenv("SYNC_INTERVAL"))
	if err != nil {
		return fmt.Errorf("SYNC_INTERVAL: %w", err)
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("no successful sync yet")
	}
	if err != nil {
		return err
	}
	if age := time.Since(info.ModTime()); age > staleAfterIntervals*interval {
		return fmt.Errorf("last successful sync was %v ago", age.Round(time.Second))
	}
	return nil
}
