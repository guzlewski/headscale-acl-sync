package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

const maxUnsent = 100

func (s *syncer) syncNodes(ctx context.Context) error {
	if s.notifier == nil && s.accessGroup == "" {
		return nil
	}
	nodes, err := s.headscale.Nodes(ctx)
	if err != nil {
		return err
	}
	joined := s.joinedNodes(nodes)
	expired, err := s.expireNodes(ctx, nodes)
	s.notify(ctx, joined, expired)
	return err
}

func (s *syncer) joinedNodes(nodes []headscale.Node) []headscale.Node {
	previous := s.seen
	s.seen = make(map[uint64]bool, len(nodes))
	var joined []headscale.Node
	for _, n := range nodes {
		s.seen[n.ID] = true
		// Nothing tells which of the first listed nodes joined while headscale-acl-sync was stopped.
		if previous != nil && !previous[n.ID] {
			s.log.Info("node joined", "node", n.GivenName, "owner", owner(n))
			joined = append(joined, n)
		}
	}
	return joined
}

func (s *syncer) expireNodes(ctx context.Context, nodes []headscale.Node) ([]headscale.Node, error) {
	if s.accessGroup == "" {
		return nil, nil
	}
	allowed, err := s.allowedEmails(ctx)
	if err != nil {
		return nil, err
	}
	var expired []headscale.Node
	var errs []error
	for _, n := range nodes {
		if !expirable(n, allowed) {
			continue
		}
		if !s.dryRun {
			if err := s.headscale.ExpireNode(ctx, n.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			expired = append(expired, n)
		}
		s.logChange("node expired", "node", n.GivenName, "owner", owner(n))
	}
	return expired, errors.Join(errs...)
}

func (s *syncer) allowedEmails(ctx context.Context) (map[string]bool, error) {
	members, err := s.authentik.MembersWithSubgroups(ctx, s.accessGroup)
	if err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("access group %q has no active members with an email: refusing to expire every node", s.accessGroup)
	}
	emails, err := s.headscale.UserEmails(ctx)
	if err != nil {
		return nil, err
	}
	// As in the group sync, a second account with a member's email mustn't keep its nodes.
	known, _ := indexEmails(emails)
	allowed := map[string]bool{}
	for _, member := range members {
		key := strings.ToLower(member)
		if _, ok := known[key]; ok {
			allowed[key] = true
		}
	}
	return allowed, nil
}

// Tagged nodes belong to their tags, not to the user who added them.
func expirable(n headscale.Node, allowed map[string]bool) bool {
	return len(n.Tags) == 0 && n.User.Provider == "oidc" && n.User.Email != "" &&
		!allowed[strings.ToLower(n.User.Email)] && !n.Expired(time.Now())
}

func (s *syncer) notify(ctx context.Context, joined, expired []headscale.Node) {
	if s.notifier == nil {
		return
	}
	lines := s.unsent
	for _, n := range joined {
		lines = append(lines, fmt.Sprintf("Device %s of %s joined the tailnet.", n.GivenName, owner(n)))
	}
	for _, n := range expired {
		lines = append(lines, fmt.Sprintf("Device %s of %s expired: not in the Authentik group %s.",
			n.GivenName, owner(n), s.accessGroup))
	}
	if len(lines) == 0 {
		return
	}
	if err := s.notifier.Notify(ctx, lines); err != nil {
		s.log.Warn("notification failed", "err", err)
		s.unsent = lines[max(0, len(lines)-maxUnsent):]
		return
	}
	s.unsent = nil
}

func owner(n headscale.Node) string {
	if len(n.Tags) > 0 {
		return strings.Join(n.Tags, ", ")
	}
	return cmp.Or(n.User.Email, n.User.Name)
}
