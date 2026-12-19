package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/guzlewski/headscale-acl-sync/internal/authentik"
	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
	"github.com/guzlewski/headscale-acl-sync/internal/policy"
)

type authentikAPI interface {
	Groups(ctx context.Context) ([]authentik.Group, error)
}

type headscaleAPI interface {
	Policy(ctx context.Context) (string, error)
	SetPolicy(ctx context.Context, policy string) error
	Nodes(ctx context.Context) ([]headscale.Node, error)
	Users(ctx context.Context) ([]headscale.User, error)
	ExpireNode(ctx context.Context, id uint64) error
	PreAuthKeys(ctx context.Context) ([]headscale.PreAuthKey, error)
	ExpirePreAuthKey(ctx context.Context, id uint64) error
}

type syncer struct {
	authentik   authentikAPI
	headscale   headscaleAPI
	issuer      string
	prefix      string
	accessGroup string
	dryRun      bool
	log         *slog.Logger
}

// Whatever makes the access group untrustworthy, such as a wrong OIDC_ISSUER or a token that can't see
// users, would both cut off everybody and empty every group, so neither job runs then. Otherwise they
// run independently: cutting off access mustn't depend on the policy.
func (s *syncer) sync(ctx context.Context) error {
	snap, err := s.read(ctx)
	if err != nil {
		return fmt.Errorf("refusing to sync: %w", err)
	}
	return errors.Join(s.cutOff(ctx, snap), s.syncGroups(ctx, snap))
}

// syncGroups reads the policy last, right before writing it: Headscale cannot reject a write based
// on a stale read.
func (s *syncer) syncGroups(ctx context.Context, snap snapshot) error {
	current, err := s.headscale.Policy(ctx)
	if err != nil {
		return err
	}
	wanted, comments := s.policyGroups(authentik.GroupMembers(snap.groups, s.prefix), snap.allowed)
	updated, changes, err := policy.SetGroups(current, wanted, comments)
	if err != nil {
		return err
	}
	if updated != current && !s.dryRun {
		if err := s.headscale.SetPolicy(ctx, updated); err != nil {
			return err
		}
	}
	for _, change := range changes {
		s.logChange("group changed", "group", change.Group, "from", change.From, "to", change.To)
	}
	return nil
}

func (s *syncer) logChange(msg string, attrs ...any) {
	if s.dryRun {
		attrs = append(attrs, "dry_run", true)
	}
	s.log.Info(msg, attrs...)
}

// policyGroups lists members by provider ID, which Headscale matches before emails and names. Only
// Authentik can issue one, so nobody can take a member's place, even before the member's first sign-in.
// Members outside the access group are left out, so one who signs in again lands in no group.
func (s *syncer) policyGroups(groups map[string][]authentik.Member, allowed map[string]bool) (map[string][]string, map[string]string) {
	wanted, comments := map[string][]string{}, map[string]string{}
	for suffix, members := range groups {
		if !policy.ValidGroupName(suffix) {
			s.log.Warn("skipping Authentik group: invalid policy group name after the prefix", "group", s.prefix+suffix)
			continue
		}
		refs := []string{}
		for _, m := range members {
			// Headscale requires an "@" in a user reference and strips it before matching.
			id := s.providerID(m)
			if !allowed[id] {
				s.log.Warn("skipping Authentik group member: not in the access group", "group", s.prefix+suffix, "member", cmp.Or(m.Email, m.Username))
				continue
			}
			ref := id + "@"
			refs = append(refs, ref)
			comments[ref] = cmp.Or(m.Email, m.Username)
		}
		wanted["group:"+suffix] = refs
	}
	return wanted, comments
}

// providerID is the ID that Headscale gives the member at their first sign-in, as long as the
// Authentik provider keeps its default subject mode, the hashed user ID.
func (s *syncer) providerID(m authentik.Member) string {
	return s.issuer + "/" + m.UID
}
