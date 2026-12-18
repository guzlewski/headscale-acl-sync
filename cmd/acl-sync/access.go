package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/guzlewski/headscale-acl-sync/internal/authentik"
	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

// snapshot is what a sync reads before it changes anything: what users can reach the tailnet with,
// whose provider IDs may (allowed), and Authentik's groups.
type snapshot struct {
	nodes   []headscale.Node
	keys    []headscale.PreAuthKey
	allowed map[string]bool
	groups  []authentik.Group
}

// read reads Headscale first, so a user who joins the access group and signs in between the reads isn't
// cut off.
func (s *syncer) read(ctx context.Context) (snapshot, error) {
	var snap snapshot
	var users []headscale.User
	var err error
	if snap.nodes, err = s.headscale.Nodes(ctx); err != nil {
		return snapshot{}, err
	}
	if snap.keys, err = s.headscale.PreAuthKeys(ctx); err != nil {
		return snapshot{}, err
	}
	if users, err = s.headscale.Users(ctx); err != nil {
		return snapshot{}, err
	}
	if snap.groups, err = s.authentik.Groups(ctx); err != nil {
		return snapshot{}, err
	}
	members, err := authentik.MembersWithSubgroups(snap.groups, s.accessGroup)
	if err != nil {
		return snapshot{}, err
	}
	snap.allowed = map[string]bool{}
	for _, m := range members {
		snap.allowed[s.providerID(m)] = true
	}
	if !memberSignedIn(users, snap.allowed) {
		return snapshot{}, fmt.Errorf("no Headscale user is a member of access group %q (is OIDC_ISSUER Headscale's oidc.issuer?)", s.accessGroup)
	}
	return snap, nil
}

// memberSignedIn proves the provider IDs right: an empty access group, a wrong OIDC_ISSUER or another
// subject mode matches no Headscale user. Before anyone signs in, there is nothing to prove and nobody
// to cut off.
func memberSignedIn(users []headscale.User, allowed map[string]bool) bool {
	oidcUsers := false
	for _, u := range users {
		if u.Provider == "oidc" {
			if allowed[u.ProviderID] {
				return true
			}
			oidcUsers = true
		}
	}
	return !oidcUsers
}

// cutOff expires the keys first, so an expired node can't register again with one in between.
func (s *syncer) cutOff(ctx context.Context, snap snapshot) error {
	now := time.Now()
	var errs []error
	for _, k := range snap.keys {
		if revocable(k, snap.allowed, now) {
			errs = append(errs, s.expire(func() error { return s.headscale.ExpirePreAuthKey(ctx, k.ID) },
				"pre-auth key expired", "key", k.ID, "owner", owner(*k.User)))
		}
	}
	for _, n := range snap.nodes {
		if expirable(n, snap.allowed, now) {
			errs = append(errs, s.expire(func() error { return s.headscale.ExpireNode(ctx, n.ID) },
				"node expired", "node", n.GivenName, "owner", owner(n.User)))
		}
	}
	return errors.Join(errs...)
}

// expire logs the change only once it's made, or instead of making it in a dry run.
func (s *syncer) expire(call func() error, msg string, attrs ...any) error {
	if !s.dryRun {
		if err := call(); err != nil {
			return err
		}
	}
	s.logChange(msg, attrs...)
	return nil
}

func owner(u headscale.User) string {
	return cmp.Or(u.Email, u.Name)
}

// Tagged nodes belong to their tags, not to the user who added them.
func expirable(n headscale.Node, allowed map[string]bool, now time.Time) bool {
	return len(n.Tags) == 0 && n.User.Provider == "oidc" && !allowed[n.User.ProviderID] && !n.Expired(now)
}

// A key with tags adds tagged nodes, which belong to their tags too.
func revocable(k headscale.PreAuthKey, allowed map[string]bool, now time.Time) bool {
	return len(k.Tags) == 0 && k.User != nil && k.User.Provider == "oidc" && !allowed[k.User.ProviderID] && k.Usable(now)
}
