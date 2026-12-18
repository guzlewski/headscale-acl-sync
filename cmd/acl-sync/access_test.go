package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guzlewski/headscale-acl-sync/internal/authentik"
	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

func oidcNode(id uint64, name, owner string) headscale.Node {
	return headscale.Node{ID: id, GivenName: name, User: oidcUser(owner)}
}

func expiringAt(n headscale.Node, expiry time.Time) headscale.Node {
	n.Expiry = &expiry
	return n
}

func reusableKey(id uint64, owner string) headscale.PreAuthKey {
	u := oidcUser(owner)
	return headscale.PreAuthKey{ID: id, User: &u, Reusable: true}
}

// newNodeSyncer makes the owners of the nodes Headscale's users.
func newNodeSyncer(accessGroup []authentik.Member, nodes ...headscale.Node) (*syncer, *fakeHeadscale, *bytes.Buffer) {
	hs := &fakeHeadscale{policy: `{}`, nodes: nodes}
	for _, n := range nodes {
		if !slices.Contains(hs.users, n.User) {
			hs.users = append(hs.users, n.User)
		}
	}
	s, logs := newTestSyncer(&fakeAuthentik{access: accessGroup}, hs)
	return s, hs, logs
}

func TestSyncExpiresOnlyTheNodesOfOIDCUsersOutsideTheAccessGroup(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	tagged := oidcNode(3, "router", "bob")
	tagged.Tags = []string{"tag:router"}
	cliNode := oidcNode(4, "cli", "bob")
	cliNode.User.Provider = "cli"
	otherIssuer := oidcNode(5, "other-issuer", "alice")
	otherIssuer.User.ProviderID = "https://other.test/alice-uid"
	otherIssuer.User.Email = ""
	s, hs, logs := newNodeSyncer(members("alice"),
		oidcNode(1, "laptop", "alice"),
		oidcNode(2, "phone", "bob"),
		tagged,
		cliNode,
		otherIssuer,
		expiringAt(oidcNode(6, "expired", "bob"), past),
		expiringAt(oidcNode(7, "never-expires", "bob"), time.Time{}),
		expiringAt(oidcNode(8, "tablet", "bob"), future),
	)

	mustSync(t, s)

	if want := []uint64{2, 5, 7, 8}; !slices.Equal(hs.expired, want) {
		t.Errorf("expired nodes %v, want %v", hs.expired, want)
	}
	for _, line := range []string{`msg="node expired" node=phone owner=bob@example.com`, `msg="node expired" node=other-issuer owner=alice`} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("logs lack %q:\n%s", line, logs)
		}
	}
}

func TestSyncExpiresOnlyTheUsableKeysOfOIDCUsersOutsideTheAccessGroup(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	key := func(id uint64, change func(*headscale.PreAuthKey)) headscale.PreAuthKey {
		k := reusableKey(id, "bob")
		change(&k)
		return k
	}
	s, hs, logs := newNodeSyncer(members("alice"), oidcNode(1, "laptop", "alice"))
	hs.keys = []headscale.PreAuthKey{
		reusableKey(1, "bob"),
		reusableKey(2, "alice"),
		key(3, func(k *headscale.PreAuthKey) { k.Tags = []string{"tag:router"} }),
		key(4, func(k *headscale.PreAuthKey) { k.User.Provider = "cli" }),
		key(5, func(k *headscale.PreAuthKey) { k.Reusable, k.Used = false, true }),
		key(6, func(k *headscale.PreAuthKey) { k.Used = true }),
		key(7, func(k *headscale.PreAuthKey) { k.Expiration = &past }),
		key(8, func(k *headscale.PreAuthKey) { k.Expiration = &time.Time{} }),
		key(9, func(k *headscale.PreAuthKey) { k.Expiration = &future }),
		{ID: 10, Tags: []string{"tag:ci"}},
	}

	mustSync(t, s)

	if want := []uint64{1, 6, 9}; !slices.Equal(hs.expiredKeys, want) {
		t.Errorf("expired keys %v, want %v", hs.expiredKeys, want)
	}
	if line := `msg="pre-auth key expired" key=1 owner=bob@example.com`; !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
}

func TestSyncKeepsTheNodeOfAMemberWhoJoinsWhileNodesAreRead(t *testing.T) {
	s, hs, _ := newNodeSyncer(members("alice"), oidcNode(1, "laptop", "alice"), oidcNode(2, "phone", "bob"))
	ak := s.authentik.(*fakeAuthentik)
	hs.onNodes = func() { ak.access = members("alice", "bob") }

	mustSync(t, s)

	if len(hs.expired) != 0 {
		t.Errorf("expired nodes %v, want none", hs.expired)
	}
}

func TestSyncDryRunOnlyLogsExpiredNodesAndKeys(t *testing.T) {
	s, hs, logs := newNodeSyncer(members("alice"), oidcNode(1, "laptop", "alice"), oidcNode(2, "phone", "bob"))
	hs.keys = []headscale.PreAuthKey{reusableKey(3, "bob")}
	s.dryRun = true

	mustSync(t, s)

	if len(hs.expired) != 0 || len(hs.expiredKeys) != 0 {
		t.Errorf("dry run expired nodes %v and keys %v", hs.expired, hs.expiredKeys)
	}
	for _, line := range []string{
		`msg="node expired" node=phone owner=bob@example.com dry_run=true`,
		`msg="pre-auth key expired" key=3 owner=bob@example.com dry_run=true`,
	} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("logs lack %q:\n%s", line, logs)
		}
	}
}

func TestSyncChangesNothingUnlessAMemberIsAHeadscaleUser(t *testing.T) {
	alice, bob := oidcUser("alice"), oidcUser("bob")
	phone := oidcNode(2, "phone", "bob")
	admin := headscale.User{Name: "admin", Provider: "cli"}
	tests := map[string]struct {
		accessGroup []authentik.Member
		issuer      string
		users       []headscale.User
		nodes       []headscale.Node
		wantErr     string
		wantExpired []uint64
	}{
		"no members":                      {nil, testIssuer, []headscale.User{alice, bob}, []headscale.Node{phone}, "refusing to sync", nil},
		"another issuer":                  {members("alice"), "https://wrong.test", []headscale.User{alice, bob}, []headscale.Node{phone}, "is OIDC_ISSUER", nil},
		"another issuer, no nodes yet":    {members("alice"), "https://wrong.test", []headscale.User{alice}, nil, "is OIDC_ISSUER", nil},
		"member never signed in":          {members("alice"), testIssuer, []headscale.User{bob}, []headscale.Node{phone}, "refusing to sync", nil},
		"member signed in, without nodes": {members("alice"), testIssuer, []headscale.User{alice, bob}, []headscale.Node{phone}, "", []uint64{2}},
		"nobody signed in through OIDC":   {nil, testIssuer, []headscale.User{admin}, nil, "", nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, hs, _ := newNodeSyncer(tt.accessGroup, tt.nodes...)
			s.issuer = tt.issuer
			hs.users = tt.users

			err := s.sync(t.Context())

			if !errorContains(err, tt.wantErr) || !slices.Equal(hs.expired, tt.wantExpired) {
				t.Errorf("error %v, expired %v; want %q and %v expired", err, hs.expired, tt.wantErr, tt.wantExpired)
			}
			if wrote := hs.writes > 0; wrote != (tt.wantErr == "") {
				t.Errorf("policy written: %v, want it written only without an error", wrote)
			}
		})
	}
}

func TestSyncChangesNothingWhenItCantReadWhoHasAccess(t *testing.T) {
	failure := errors.New("502 Bad Gateway")
	tests := map[string]struct {
		fail    func(*syncer, *fakeHeadscale)
		wantErr string
	}{
		"Authentik groups":        {func(s *syncer, _ *fakeHeadscale) { s.authentik.(*fakeAuthentik).err = failure }, "502"},
		"access group missing":    {func(s *syncer, _ *fakeHeadscale) { s.accessGroup = "vpn" }, `group "vpn" not found in Authentik`},
		"Headscale nodes":         {func(_ *syncer, hs *fakeHeadscale) { hs.nodesErr = failure }, "502"},
		"Headscale users":         {func(_ *syncer, hs *fakeHeadscale) { hs.usersErr = failure }, "502"},
		"Headscale pre-auth keys": {func(_ *syncer, hs *fakeHeadscale) { hs.keysErr = failure }, "502"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, hs, _ := newNodeSyncer(members("alice"), oidcNode(1, "laptop", "alice"), oidcNode(2, "phone", "bob"))
			tt.fail(s, hs)

			err := s.sync(t.Context())

			if !errorContains(err, "refusing to sync: "+tt.wantErr) || len(hs.expired) != 0 || len(hs.expiredKeys) != 0 || hs.writes != 0 {
				t.Errorf("error %v, expired nodes %v and keys %v, policy written %d times; want %q, nothing expired and no write",
					err, hs.expired, hs.expiredKeys, hs.writes, tt.wantErr)
			}
		})
	}
}

func TestSyncKeepsExpiringAfterAFailure(t *testing.T) {
	s, hs, logs := newNodeSyncer(members("alice"),
		oidcNode(1, "phone", "bob"), oidcNode(2, "tablet", "bob"), oidcNode(3, "laptop", "alice"))
	hs.expireErr = map[uint64]error{1: errors.New("node not found")}
	hs.keys = []headscale.PreAuthKey{reusableKey(4, "bob")}
	hs.expireKeyErr = errors.New("key not found")

	err := s.sync(t.Context())

	if !errorContains(err, "node not found") || !errorContains(err, "key not found") ||
		!slices.Equal(hs.expired, []uint64{2}) || hs.writes != 1 {
		t.Errorf("error %v, expired %v, policy written %d times; want both failures, node 2 expired and the policy written",
			err, hs.expired, hs.writes)
	}
	if strings.Contains(logs.String(), "node=phone") || strings.Contains(logs.String(), "key=4") {
		t.Errorf("logs report a failed expiry as done:\n%s", logs)
	}
}

func TestSyncExpiresNodesWhenTheGroupSyncFails(t *testing.T) {
	tests := map[string]struct {
		fail    func(*fakeHeadscale)
		wantErr string
	}{
		"no policy loaded":     {func(hs *fakeHeadscale) { hs.policy = "" }, "is one loaded?"},
		"policy can't be read": {func(hs *fakeHeadscale) { hs.readErr = errors.New("500 Internal Server Error") }, "500"},
		"policy rejected":      {func(hs *fakeHeadscale) { hs.writeErr = errors.New("400 Bad Request") }, "400"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, hs, _ := newNodeSyncer(members("alice"), oidcNode(1, "laptop", "alice"), oidcNode(2, "phone", "bob"))
			tt.fail(hs)

			err := s.sync(t.Context())

			if !errorContains(err, tt.wantErr) || !slices.Equal(hs.expired, []uint64{2}) || hs.writes != 0 {
				t.Errorf("error %v, expired %v, policy written %d times; want %q, node 2 expired and no write",
					err, hs.expired, hs.writes, tt.wantErr)
			}
		})
	}
}
