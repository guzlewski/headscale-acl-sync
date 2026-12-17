package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/guzlewski/headscale-acl-sync/internal/headscale"
)

type fakeAuthentik struct {
	groups map[string][]string
	err    error
}

func (f fakeAuthentik) GroupMembers(_ context.Context, prefix string) (map[string][]string, error) {
	groups := map[string][]string{}
	for name, members := range f.groups {
		if strings.HasPrefix(name, prefix) {
			groups[name] = members
		}
	}
	return groups, f.err
}

func (f fakeAuthentik) MembersWithSubgroups(_ context.Context, name string) ([]string, error) {
	return f.groups[name], f.err
}

type fakeHeadscale struct {
	emails    []string
	policy    string
	writes    int
	readErr   error
	writeErr  error
	nodes     []headscale.Node
	nodesErr  error
	expired   []uint64
	expireErr map[uint64]error
}

func (f *fakeHeadscale) UserEmails(context.Context) ([]string, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.emails, nil
}

func (f *fakeHeadscale) Policy(context.Context) (string, error) { return f.policy, f.readErr }

func (f *fakeHeadscale) Nodes(context.Context) ([]headscale.Node, error) { return f.nodes, f.nodesErr }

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

func newTestSyncer(authentik fakeAuthentik, headscale *fakeHeadscale, dryRun bool) (*syncer, *bytes.Buffer) {
	var logs bytes.Buffer
	return &syncer{
		authentik: authentik,
		headscale: headscale,
		prefix:    "headscale-",
		dryRun:    dryRun,
		log:       slog.New(slog.NewTextHandler(&logs, nil)),
	}, &logs
}

func mustSync(t *testing.T, s *syncer) {
	t.Helper()
	if err := s.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSyncWritesAuthentikGroupsByTheirHeadscaleEmails(t *testing.T) {
	authentik := fakeAuthentik{groups: map[string][]string{
		"headscale-admin": {"Alice@Example.com", "carol@example.com", "alice@example.com"}, // carol has no Headscale user
		"headscale-empty": {},
		"headscale":       {"bob@example.com"}, // no prefix
	}}
	headscale := &fakeHeadscale{
		emails: []string{"alice@example.com", "bob@example.com"},
		policy: `{"groups": {"group:admin": [], "group:server": ["bob@example.com"]}}`,
	}
	s, logs := newTestSyncer(authentik, headscale, false)

	mustSync(t, s)

	want := `{"groups": {"group:admin": ["alice@example.com"], "group:server": [], "group:empty": []}}`
	if headscale.policy != want || headscale.writes != 1 {
		t.Errorf("policy written %d times:\n%s\nwant:\n%s", headscale.writes, headscale.policy, want)
	}
	for _, line := range []string{
		`msg="group changed" group=group:admin from=[] to=[alice@example.com]` + "\n",
		`msg="group changed" group=group:empty from=[] to=[]` + "\n",
		`msg="group changed" group=group:server from=[bob@example.com] to=[]` + "\n",
	} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("logs lack %q:\n%s", line, logs)
		}
	}
}

func TestSyncDoesNotWriteAPolicyInSync(t *testing.T) {
	authentik := fakeAuthentik{groups: map[string][]string{"headscale-admin": {"alice@example.com"}}}
	headscale := &fakeHeadscale{
		emails: []string{"alice@example.com"},
		policy: `{"groups": {"group:admin": ["alice@example.com"]}}`,
	}
	s, _ := newTestSyncer(authentik, headscale, false)

	mustSync(t, s)

	if headscale.writes != 0 {
		t.Errorf("policy written %d times", headscale.writes)
	}
}

func TestSyncDryRunOnlyLogs(t *testing.T) {
	authentik := fakeAuthentik{groups: map[string][]string{"headscale-admin": {"alice@example.com"}}}
	headscale := &fakeHeadscale{emails: []string{"alice@example.com"}, policy: `{"groups": {"group:admin": []}}`}
	s, logs := newTestSyncer(authentik, headscale, true)

	mustSync(t, s)

	if headscale.writes != 0 {
		t.Errorf("dry run wrote the policy %d times", headscale.writes)
	}
	if line := "group=group:admin from=[] to=[alice@example.com] dry_run=true"; !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
}

func TestSyncLeavesOutEmailsSharedByHeadscaleUsers(t *testing.T) {
	authentik := fakeAuthentik{groups: map[string][]string{"headscale-admin": {"alice@example.com", "bob@example.com"}}}
	headscale := &fakeHeadscale{
		emails: []string{"alice@example.com", "Alice@Example.com", "bob@example.com", "bob@example.com"},
		policy: `{"groups": {"group:admin": ["alice@example.com"]}}`,
	}
	s, logs := newTestSyncer(authentik, headscale, false)

	mustSync(t, s)

	if want := `{"groups": {"group:admin": []}}`; headscale.policy != want {
		t.Errorf("policy %s, want %s", headscale.policy, want)
	}
	if got := strings.Count(logs.String(), "skipping email shared by several Headscale users"); got != 2 {
		t.Errorf("%d emails skipped, want 2:\n%s", got, logs)
	}
}

func TestSyncSkipsGroupsWithInvalidNames(t *testing.T) {
	authentik := fakeAuthentik{groups: map[string][]string{
		"headscale-":         {"alice@example.com"},
		"headscale-a/b":      {"alice@example.com"},
		"headscale-a b":      {"alice@example.com"},
		`headscale-a"b`:      {"alice@example.com"},
		"headscale-Ops_1.eu": {"alice@example.com"},
	}}
	headscale := &fakeHeadscale{emails: []string{"alice@example.com"}, policy: `{"groups": {"group:x": []}}`}
	s, logs := newTestSyncer(authentik, headscale, false)

	mustSync(t, s)

	if want := `{"groups": {"group:x": [], "group:Ops_1.eu": ["alice@example.com"]}}`; headscale.policy != want {
		t.Errorf("policy %s, want %s", headscale.policy, want)
	}
	if got := strings.Count(logs.String(), "skipping Authentik group"); got != 4 {
		t.Errorf("%d groups skipped, want 4:\n%s", got, logs)
	}
}

func TestSyncFailsWithoutWriting(t *testing.T) {
	failure := errors.New("unreachable")
	tests := []struct {
		name      string
		authentik fakeAuthentik
		headscale fakeHeadscale
		wantErr   string
	}{
		{"Authentik fails", fakeAuthentik{err: failure}, fakeHeadscale{policy: `{}`}, "unreachable"},
		{"Headscale fails", fakeAuthentik{}, fakeHeadscale{readErr: failure}, "unreachable"},
		{"no policy loaded", fakeAuthentik{}, fakeHeadscale{}, "is one loaded?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newTestSyncer(tt.authentik, &tt.headscale, false)

			err := s.sync(t.Context())

			if !errorContains(err, tt.wantErr) || tt.headscale.writes != 0 {
				t.Errorf("error %v, policy written %d times; want %q and no write", err, tt.headscale.writes, tt.wantErr)
			}
		})
	}
}

func TestSyncLogsChangesOnlyOnceWritten(t *testing.T) {
	authentik := fakeAuthentik{groups: map[string][]string{"headscale-admin": {"alice@example.com"}}}
	headscale := &fakeHeadscale{emails: []string{"alice@example.com"}, policy: `{}`, writeErr: errors.New("invalid policy")}
	s, logs := newTestSyncer(authentik, headscale, false)

	err := s.sync(t.Context())

	if !errorContains(err, "invalid policy") || strings.Contains(logs.String(), "group changed") {
		t.Errorf("error %v, logs:\n%s\nwant the error and no change logged", err, logs)
	}
}
