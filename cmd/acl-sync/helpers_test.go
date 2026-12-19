package main

import (
	"bytes"
	"cmp"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guzlewski/headscale-acl-sync/internal/authentik"
	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

// An empty want means no error is expected.
func errorContains(err error, want string) bool {
	if want == "" {
		return err == nil
	}
	return err != nil && strings.Contains(err.Error(), want)
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const testIssuer = "https://sso.test"

func member(username string) authentik.Member {
	return authentik.Member{UID: username + "-uid", Username: username, Email: username + "@example.com"}
}

func members(usernames ...string) []authentik.Member {
	var ms []authentik.Member
	for _, username := range usernames {
		ms = append(ms, member(username))
	}
	return ms
}

// oidcUser is the Headscale user of a member who signed in.
func oidcUser(username string) headscale.User {
	return headscale.User{Name: username, Email: username + "@example.com", Provider: "oidc", ProviderID: testIssuer + "/" + username + "-uid"}
}

// fakeAuthentik serves the prefix groups, keyed by the name without the prefix (headscale- unless set),
// and the access group, which holds all their members unless access is set.
type fakeAuthentik struct {
	prefix string
	groups map[string][]authentik.Member
	access []authentik.Member
	err    error
}

func (f *fakeAuthentik) Groups(context.Context) ([]authentik.Group, error) {
	access := f.access
	if access == nil {
		for _, members := range f.groups {
			access = append(access, members...)
		}
	}
	groups := []authentik.Group{fakeGroup("headscale", access)}
	for suffix, members := range f.groups {
		groups = append(groups, fakeGroup(cmp.Or(f.prefix, "headscale-")+suffix, members))
	}
	return groups, f.err
}

func fakeGroup(name string, members []authentik.Member) authentik.Group {
	g := authentik.Group{PK: "pk-" + name, Name: name, Users: []authentik.User{}}
	for _, m := range members {
		g.Users = append(g.Users, authentik.User{Member: m, IsActive: true})
	}
	return g
}

type fakeHeadscale struct {
	policy    string
	writes    int
	readErr   error
	writeErr  error
	nodes     []headscale.Node
	nodesErr  error
	onNodes   func()
	users     []headscale.User
	usersErr  error
	expired   []uint64
	expireErr map[uint64]error

	keys         []headscale.PreAuthKey
	keysErr      error
	expiredKeys  []uint64
	expireKeyErr error
}

func (f *fakeHeadscale) Policy(context.Context) (string, error) { return f.policy, f.readErr }

func (f *fakeHeadscale) Nodes(context.Context) ([]headscale.Node, error) {
	if f.onNodes != nil {
		f.onNodes()
	}
	return f.nodes, f.nodesErr
}

func (f *fakeHeadscale) Users(context.Context) ([]headscale.User, error) { return f.users, f.usersErr }

func (f *fakeHeadscale) PreAuthKeys(context.Context) ([]headscale.PreAuthKey, error) {
	return f.keys, f.keysErr
}

func (f *fakeHeadscale) ExpirePreAuthKey(_ context.Context, id uint64) error {
	if f.expireKeyErr != nil {
		return f.expireKeyErr
	}
	f.expiredKeys = append(f.expiredKeys, id)
	return nil
}

func (f *fakeHeadscale) ExpireNode(_ context.Context, id uint64) error {
	if err := f.expireErr[id]; err != nil {
		return err
	}
	f.expired = append(f.expired, id)
	return nil
}

func (f *fakeHeadscale) SetPolicy(_ context.Context, policy string) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.policy = policy
	f.writes++
	return nil
}

func newTestSyncer(ak *fakeAuthentik, hs *fakeHeadscale) (*syncer, *bytes.Buffer) {
	var logs bytes.Buffer
	return &syncer{
		authentik:   ak,
		headscale:   hs,
		issuer:      testIssuer,
		prefix:      "headscale-",
		accessGroup: "headscale",
		log:         slog.New(slog.NewTextHandler(&logs, nil)),
	}, &logs
}

func mustSync(t *testing.T, s *syncer) {
	t.Helper()
	if err := s.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
}
