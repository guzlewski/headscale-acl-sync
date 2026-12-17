package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

type fakeNotifier struct {
	messages [][]string
	err      error
}

func (f *fakeNotifier) Notify(_ context.Context, lines []string) error {
	if f.err != nil {
		return f.err
	}
	f.messages = append(f.messages, lines)
	return nil
}

func oidcNode(id uint64, name, email string) headscale.Node {
	return headscale.Node{ID: id, GivenName: name, User: headscale.User{Name: name + "-user", Email: email, Provider: "oidc"}}
}

func expiringAt(n headscale.Node, expiry time.Time) headscale.Node {
	n.Expiry = &expiry
	return n
}

func newNodeSyncer(nodes ...headscale.Node) (*syncer, *fakeHeadscale, *fakeNotifier, *bytes.Buffer) {
	hs := &fakeHeadscale{policy: `{}`, nodes: nodes}
	for _, n := range nodes {
		if n.User.Email != "" && !slices.Contains(hs.emails, n.User.Email) {
			hs.emails = append(hs.emails, n.User.Email)
		}
	}
	s, logs := newTestSyncer(fakeAuthentik{}, hs, false)
	notifier := &fakeNotifier{}
	s.notifier = notifier
	return s, hs, notifier, logs
}

func withAccessGroup(s *syncer, members ...string) {
	s.accessGroup = "headscale"
	s.authentik = fakeAuthentik{groups: map[string][]string{"headscale": members}}
}

func TestSyncListsNoNodesWhileBothFeaturesAreOff(t *testing.T) {
	s, _ := newTestSyncer(fakeAuthentik{}, &fakeHeadscale{policy: `{}`, nodesErr: errors.New("nodes listed")}, false)

	mustSync(t, s)
}

func TestSyncExpiresOnlyTheNodesOfOIDCUsersOutsideTheAccessGroup(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	tagged := oidcNode(3, "router", "bob@example.com")
	tagged.Tags = []string{"tag:router"}
	cliUser := oidcNode(4, "cli", "bob@example.com")
	cliUser.User.Provider = ""
	s, hs, notifier, _ := newNodeSyncer(
		oidcNode(1, "member-in-another-case", "Alice@EXAMPLE.com"),
		oidcNode(2, "phone", "bob@example.com"),
		tagged,
		cliUser,
		oidcNode(5, "no-email", ""),
		expiringAt(oidcNode(6, "expired", "bob@example.com"), past),
		expiringAt(oidcNode(7, "never-expires", "bob@example.com"), time.Time{}),
		expiringAt(oidcNode(8, "tablet", "bob@example.com"), future),
	)
	withAccessGroup(s, "alice@Example.com")

	mustSync(t, s)

	if want := []uint64{2, 7, 8}; !slices.Equal(hs.expired, want) {
		t.Errorf("expired nodes %v, want %v", hs.expired, want)
	}
	want := [][]string{{
		"Device phone of bob@example.com expired: not in the Authentik group headscale.",
		"Device never-expires of bob@example.com expired: not in the Authentik group headscale.",
		"Device tablet of bob@example.com expired: not in the Authentik group headscale.",
	}}
	if !reflect.DeepEqual(notifier.messages, want) {
		t.Errorf("notifications %q, want %q", notifier.messages, want)
	}
}

func TestSyncExpiresNodesWithoutANotifier(t *testing.T) {
	s, hs, _, _ := newNodeSyncer(oidcNode(2, "phone", "bob@example.com"))
	withAccessGroup(s, "alice@example.com")
	s.notifier = nil

	mustSync(t, s)

	if !slices.Equal(hs.expired, []uint64{2}) {
		t.Errorf("expired nodes %v, want 2", hs.expired)
	}
}

func TestSyncExpiresTheNodesOfAMemberEmailThatSeveralHeadscaleUsersShare(t *testing.T) {
	s, hs, _, _ := newNodeSyncer(oidcNode(1, "laptop", "alice@example.com"))
	hs.emails = []string{"alice@example.com", "Alice@example.com"}
	withAccessGroup(s, "alice@example.com")

	mustSync(t, s)

	if !slices.Equal(hs.expired, []uint64{1}) {
		t.Errorf("expired nodes %v, want 1", hs.expired)
	}
}

func TestSyncDryRunOnlyLogsExpiredNodes(t *testing.T) {
	s, hs, notifier, logs := newNodeSyncer(oidcNode(2, "phone", "bob@example.com"))
	withAccessGroup(s, "alice@example.com")
	s.dryRun = true

	mustSync(t, s)

	if len(hs.expired) != 0 || len(notifier.messages) != 0 {
		t.Errorf("dry run expired %v and sent %q", hs.expired, notifier.messages)
	}
	if line := `msg="node expired" node=phone owner=bob@example.com dry_run=true`; !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
}

func TestSyncExpiresNothingWithoutTheMembers(t *testing.T) {
	tests := map[string]struct {
		fail    func(*syncer, *fakeHeadscale)
		wantErr string
	}{
		"no members": {func(s *syncer, _ *fakeHeadscale) { withAccessGroup(s) }, "refusing to expire every node"},
		"Authentik fails": {func(s *syncer, _ *fakeHeadscale) {
			s.authentik = fakeAuthentik{err: errors.New(`group "headscale" not found in Authentik`)}
		}, "not found"},
		"Headscale users fail": {func(_ *syncer, hs *fakeHeadscale) { hs.readErr = errors.New("503 Service Unavailable") }, "503"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, hs, _, _ := newNodeSyncer(oidcNode(1, "phone", "bob@example.com"))
			withAccessGroup(s, "alice@example.com")
			tt.fail(s, hs)

			err := s.sync(t.Context())

			if !errorContains(err, tt.wantErr) || len(hs.expired) != 0 {
				t.Errorf("error %v, expired %v; want %q and nothing expired", err, hs.expired, tt.wantErr)
			}
		})
	}
}

func TestSyncKeepsExpiringAfterAFailure(t *testing.T) {
	s, hs, notifier, _ := newNodeSyncer(oidcNode(1, "phone", "bob@example.com"), oidcNode(2, "tablet", "bob@example.com"))
	withAccessGroup(s, "alice@example.com")
	hs.expireErr = map[uint64]error{1: errors.New("node not found")}

	err := s.sync(t.Context())

	if !errorContains(err, "node not found") || !slices.Equal(hs.expired, []uint64{2}) {
		t.Errorf("error %v, expired %v; want the failure and node 2 expired", err, hs.expired)
	}
	if len(notifier.messages) != 1 || len(notifier.messages[0]) != 1 {
		t.Errorf("notifications %q, want one about node 2", notifier.messages)
	}
}

func TestSyncExpiresNodesWhenTheGroupSyncFails(t *testing.T) {
	s, hs, _, _ := newNodeSyncer(oidcNode(1, "phone", "bob@example.com"))
	withAccessGroup(s, "alice@example.com")
	hs.policy = ""

	err := s.sync(t.Context())

	if !errorContains(err, "is one loaded?") || !slices.Equal(hs.expired, []uint64{1}) {
		t.Errorf("error %v, expired %v; want the policy error and node 1 expired", err, hs.expired)
	}
}

func TestSyncAnnouncesNodesThatJoinAfterTheFirstListing(t *testing.T) {
	router := headscale.Node{ID: 3, GivenName: "router", Tags: []string{"tag:router", "tag:exit"}, User: headscale.User{Name: "tagged-devices"}}
	server := headscale.Node{ID: 4, GivenName: "server", User: headscale.User{Name: "bob-cli"}}
	s, hs, notifier, logs := newNodeSyncer(oidcNode(1, "laptop", "alice@example.com"))

	mustSync(t, s)
	hs.nodes = append(hs.nodes, oidcNode(2, "phone", "bob@example.com"), router, server)
	mustSync(t, s)
	mustSync(t, s)

	want := [][]string{{
		"Device phone of bob@example.com joined the tailnet.",
		"Device router of tag:router, tag:exit joined the tailnet.",
		"Device server of bob-cli joined the tailnet.",
	}}
	if !reflect.DeepEqual(notifier.messages, want) {
		t.Errorf("notifications %q, want %q", notifier.messages, want)
	}
	if line := `msg="node joined" node=phone owner=bob@example.com`; !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
}

func TestSyncAnnouncesNoNodeAfterAFailedListing(t *testing.T) {
	s, hs, notifier, _ := newNodeSyncer(oidcNode(1, "laptop", "alice@example.com"))
	mustSync(t, s)
	hs.nodesErr = errors.New("503 Service Unavailable")

	if err := s.sync(t.Context()); !errorContains(err, "503") {
		t.Fatalf("error %v, want the failed listing", err)
	}
	hs.nodesErr = nil
	mustSync(t, s)

	if len(notifier.messages) != 0 {
		t.Errorf("notifications %q, want none", notifier.messages)
	}
}

func TestSyncWarnsAboutAFailedNotificationAndPostsItAtTheNextSync(t *testing.T) {
	s, hs, notifier, logs := newNodeSyncer()
	mustSync(t, s)
	hs.nodes = []headscale.Node{oidcNode(1, "phone", "bob@example.com")}
	notifier.err = errors.New("429 Too Many Requests")
	mustSync(t, s)
	if !strings.Contains(logs.String(), `level=WARN msg="notification failed" err="429 Too Many Requests"`) {
		t.Errorf("logs lack the failed notification:\n%s", logs)
	}
	notifier.err = nil
	hs.nodes = append(hs.nodes, oidcNode(2, "laptop", "carol@example.com"))

	mustSync(t, s)
	mustSync(t, s)

	want := [][]string{{"Device phone of bob@example.com joined the tailnet.", "Device laptop of carol@example.com joined the tailnet."}}
	if !reflect.DeepEqual(notifier.messages, want) {
		t.Errorf("notifications %q, want %q", notifier.messages, want)
	}
	if joins := strings.Count(logs.String(), `msg="node joined" node=phone`); joins != 1 {
		t.Errorf("phone joined %d times in the logs, want once", joins)
	}
}

func TestSyncPostsOnlyTheLastUnsentLines(t *testing.T) {
	s, hs, notifier, _ := newNodeSyncer()
	mustSync(t, s)
	for id := range uint64(maxUnsent + 50) {
		hs.nodes = append(hs.nodes, oidcNode(id+1, fmt.Sprint("node-", id+1), "bob@example.com"))
	}
	notifier.err = errors.New("404 Unknown Webhook")
	mustSync(t, s)
	notifier.err = nil

	mustSync(t, s)

	if len(notifier.messages) != 1 {
		t.Fatalf("notifications %q, want one", notifier.messages)
	}
	lines := notifier.messages[0]
	if first := "Device node-51 of bob@example.com joined the tailnet."; len(lines) != maxUnsent || lines[0] != first {
		t.Errorf("posted %d lines starting with %q, want %d starting with %q", len(lines), lines[0], maxUnsent, first)
	}
}
