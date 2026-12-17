package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/guzlewski/headscale-acl-sync/internal/policy"
)

type authentikAPI interface {
	GroupMembers(ctx context.Context, prefix string) (map[string][]string, error)
}

type headscaleAPI interface {
	UserEmails(ctx context.Context) ([]string, error)
	Policy(ctx context.Context) (string, error)
	SetPolicy(ctx context.Context, policy string) error
}

type syncer struct {
	authentik authentikAPI
	headscale headscaleAPI
	prefix    string
	dryRun    bool
	log       *slog.Logger
}

// sync reads the policy last, right before writing it: Headscale cannot reject a write based on
// a stale read.
func (s syncer) sync(ctx context.Context) error {
	wanted, err := s.wantedGroups(ctx)
	if err != nil {
		return err
	}
	current, err := s.headscale.Policy(ctx)
	if err != nil {
		return err
	}
	updated, changes, err := policy.SetGroups(current, wanted)
	if err != nil {
		return err
	}
	if len(changes) > 0 && !s.dryRun {
		if err := s.headscale.SetPolicy(ctx, updated); err != nil {
			return err
		}
	}
	for _, change := range changes {
		attrs := []any{"group", change.Group, "from", change.From, "to", change.To}
		if s.dryRun {
			attrs = append(attrs, "dry_run", true)
		}
		s.log.Info("group changed", attrs...)
	}
	return nil
}

func (s syncer) wantedGroups(ctx context.Context) (map[string][]string, error) {
	emails, err := s.headscale.UserEmails(ctx)
	if err != nil {
		return nil, err
	}
	known, ambiguous := indexEmails(emails)
	for _, email := range ambiguous {
		s.log.Warn("skipping email shared by several Headscale users", "email", email)
	}
	groups, err := s.authentik.GroupMembers(ctx, s.prefix)
	if err != nil {
		return nil, err
	}
	wanted := map[string][]string{}
	for name, members := range groups {
		suffix := strings.TrimPrefix(name, s.prefix)
		if !policy.ValidGroupName(suffix) {
			s.log.Warn("skipping Authentik group: after the prefix only letters, digits, '.', '_' and '-' are allowed", "group", name)
			continue
		}
		wanted["group:"+suffix] = headscaleEmails(members, known)
	}
	return wanted, nil
}

// indexEmails leaves out emails that several Headscale users share in any case: anyone can create
// a Headscale user with a lookalike email such as Alice@example.com.
func indexEmails(emails []string) (known map[string]string, ambiguous []string) {
	known = map[string]string{}
	users := map[string]int{}
	for _, email := range emails {
		key := strings.ToLower(email)
		known[key] = email
		users[key]++
	}
	for key, count := range users {
		if count > 1 {
			ambiguous = append(ambiguous, key)
			delete(known, key)
		}
	}
	slices.Sort(ambiguous)
	return known, ambiguous
}

func headscaleEmails(members []string, known map[string]string) []string {
	emails := []string{}
	for _, member := range members {
		if email, ok := known[strings.ToLower(member)]; ok {
			emails = append(emails, email)
		}
	}
	slices.Sort(emails)
	return slices.Compact(emails)
}
