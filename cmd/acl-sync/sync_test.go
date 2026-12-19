package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/guzlewski/headscale-acl-sync/internal/authentik"
)

func TestSyncWritesMembersByTheirProviderIDs(t *testing.T) {
	carol := authentik.Member{UID: "carol-uid", Username: "carol"} // has no email and has never signed in
	ak := &fakeAuthentik{groups: map[string][]authentik.Member{
		"admin": {carol, member("bob"), member("alice"), carol},
		"empty": {},
	}}
	hs := &fakeHeadscale{
		policy: "{\n  \"groups\": {\n    \"group:admin\": [],\n    \"group:server\": [\"old@example.com\", \"https://sso.test/dave-uid@\", // dave\n    ]\n  }\n}",
	}
	s, logs := newTestSyncer(ak, hs)

	mustSync(t, s)

	want := `{
	"groups": {
		"group:admin": [
			"https://sso.test/alice-uid@", // alice@example.com
			"https://sso.test/bob-uid@", // bob@example.com
			"https://sso.test/carol-uid@", // carol
		],
		"group:empty":  [],
		"group:server": [],
	},
}
`
	if hs.policy != want || hs.writes != 1 {
		t.Errorf("policy written %d times:\n%s\nwant:\n%s", hs.writes, hs.policy, want)
	}
	for _, line := range []string{
		`msg="group changed" group=group:admin from=[] to="[alice@example.com bob@example.com carol]"` + "\n",
		`msg="group changed" group=group:server from="[dave old@example.com]" to=[]` + "\n",
	} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("logs lack %q:\n%s", line, logs)
		}
	}
	if got := strings.Count(logs.String(), "group changed"); got != 2 {
		t.Errorf("%d changes logged, want 2:\n%s", got, logs)
	}
}

func TestSyncUpdatesOutdatedCommentsSilently(t *testing.T) {
	ak := &fakeAuthentik{groups: map[string][]authentik.Member{"admin": members("alice")}}
	want := "{\"groups\": {\n\t\"group:admin\": [\n\t\t\"https://sso.test/alice-uid@\", // alice@example.com\n\t],\n}}\n"
	hs := &fakeHeadscale{policy: strings.Replace(want, "alice@example.com", "alice@old.example.com", 1)}
	s, logs := newTestSyncer(ak, hs)

	mustSync(t, s)
	mustSync(t, s)

	if hs.policy != want || hs.writes != 1 || logs.Len() != 0 {
		t.Errorf("policy written %d times:\n%s\nwant once:\n%s\nlogs, want none:\n%s", hs.writes, hs.policy, want, logs)
	}
}

func TestSyncDryRunOnlyLogs(t *testing.T) {
	ak := &fakeAuthentik{groups: map[string][]authentik.Member{"admin": members("alice")}}
	hs := &fakeHeadscale{policy: `{"groups": {"group:admin": []}}`}
	s, logs := newTestSyncer(ak, hs)
	s.dryRun = true

	mustSync(t, s)

	if hs.writes != 0 {
		t.Errorf("dry run wrote the policy %d times", hs.writes)
	}
	if line := "group=group:admin from=[] to=[alice@example.com] dry_run=true"; !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
}

func TestSyncSkipsGroupsWithInvalidNames(t *testing.T) {
	ak := &fakeAuthentik{prefix: "vpn-", groups: map[string][]authentik.Member{
		"":         members("alice"),
		"a/b":      members("alice"),
		"a b":      members("alice"),
		`a"b`:      members("alice"),
		"Ops_1.eu": members("alice"),
	}}
	hs := &fakeHeadscale{policy: `{"groups": {"group:x": []}}`}
	s, logs := newTestSyncer(ak, hs)
	s.prefix = "vpn-"

	mustSync(t, s)

	want := "{\"groups\": {\n\t\"group:Ops_1.eu\": [\n\t\t\"https://sso.test/alice-uid@\", // alice@example.com\n\t],\n\t\"group:x\": [],\n}}\n"
	if hs.policy != want {
		t.Errorf("policy %s, want %s", hs.policy, want)
	}
	if line := `msg="skipping Authentik group: invalid policy group name after the prefix" group=vpn-a/b`; !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
	if got := strings.Count(logs.String(), "skipping Authentik group"); got != 4 {
		t.Errorf("%d groups skipped, want 4:\n%s", got, logs)
	}
}

func TestSyncFailsWithoutWriting(t *testing.T) {
	failure := errors.New("unreachable")
	tests := []struct {
		name    string
		ak      fakeAuthentik
		hs      fakeHeadscale
		wantErr string
	}{
		{"Authentik fails", fakeAuthentik{err: failure}, fakeHeadscale{policy: `{}`}, "unreachable"},
		{"Headscale fails", fakeAuthentik{}, fakeHeadscale{readErr: failure}, "unreachable"},
		{"no policy loaded", fakeAuthentik{}, fakeHeadscale{}, "is one loaded?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newTestSyncer(&tt.ak, &tt.hs)

			err := s.sync(t.Context())

			if !errorContains(err, tt.wantErr) || tt.hs.writes != 0 {
				t.Errorf("error %v, policy written %d times; want %q and no write", err, tt.hs.writes, tt.wantErr)
			}
		})
	}
}

func TestSyncLogsChangesOnlyOnceWritten(t *testing.T) {
	ak := &fakeAuthentik{groups: map[string][]authentik.Member{"admin": members("alice")}}
	hs := &fakeHeadscale{policy: `{}`, writeErr: errors.New("invalid policy")}
	s, logs := newTestSyncer(ak, hs)

	err := s.sync(t.Context())

	if !errorContains(err, "invalid policy") || strings.Contains(logs.String(), "group changed") {
		t.Errorf("error %v, logs:\n%s\nwant the error and no change logged", err, logs)
	}
}

func TestSyncLeavesMembersOutsideTheAccessGroupOutOfThePolicy(t *testing.T) {
	ak := &fakeAuthentik{
		groups: map[string][]authentik.Member{"admin": members("alice", "bob")},
		access: members("alice"),
	}
	hs := &fakeHeadscale{policy: `{"groups": {}}`}
	s, logs := newTestSyncer(ak, hs)

	mustSync(t, s)

	line := `msg="skipping Authentik group member: not in the access group" group=headscale-admin member=bob@example.com`
	if !strings.Contains(logs.String(), line) {
		t.Errorf("logs lack %q:\n%s", line, logs)
	}
	if strings.Contains(hs.policy, "bob") || !strings.Contains(hs.policy, "alice-uid") {
		t.Errorf("policy:\n%s\nwant only alice", hs.policy)
	}
}
