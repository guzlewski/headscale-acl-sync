package authentik

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const testToken = "authentik-token"

type fakeUser struct {
	email  string
	active bool
}

// Two results per page, so lists span several pages.
type fakeAuthentik struct {
	groups        map[string][]fakeUser
	parents       map[string][]string
	singleParent  bool // the parent field of Authentik 2025.10
	ignoreFilters bool
}

func (f fakeAuthentik) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	var results []any
	switch r.URL.Path {
	case "/api/v3/core/groups/":
		for _, name := range slices.Sorted(maps.Keys(f.groups)) {
			results = append(results, f.group(name))
		}
	case "/api/v3/core/users/":
		for _, u := range f.users(query) {
			results = append(results, map[string]any{"email": u.email, "is_active": u.active, "groups": f.memberships(u.email)})
		}
	default:
		http.NotFound(w, r)
		return
	}
	page, _ := strconv.Atoi(query.Get("page"))
	start := min((page-1)*2, len(results))
	end := min(start+2, len(results))
	next := 0
	if end < len(results) {
		next = page + 1
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results[start:end], "pagination": map[string]any{"next": next}})
}

func (f fakeAuthentik) group(name string) map[string]any {
	g := map[string]any{"pk": "pk-" + name, "name": name}
	var parents []string
	for _, parent := range f.parents[name] {
		parents = append(parents, "pk-"+parent)
	}
	switch {
	case !f.singleParent:
		g["parents"] = parents
	case len(parents) > 0:
		g["parent"] = parents[0]
	default:
		g["parent"] = nil
	}
	return g
}

func (f fakeAuthentik) users(query url.Values) []fakeUser {
	if f.ignoreFilters {
		var all []fakeUser
		for _, name := range slices.Sorted(maps.Keys(f.groups)) {
			all = append(all, f.groups[name]...)
		}
		return all
	}
	return slices.DeleteFunc(slices.Clone(f.groups[query.Get("groups_by_name")]), func(u fakeUser) bool {
		return !u.active && query.Get("is_active") == "true"
	})
}

func (f fakeAuthentik) memberships(email string) []string {
	pks := []string{}
	for name, members := range f.groups {
		if slices.ContainsFunc(members, func(u fakeUser) bool { return u.email == email }) {
			pks = append(pks, "pk-"+name)
		}
	}
	return pks
}

func newTestClient(t *testing.T, handler http.Handler, token string) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return New(base, token)
}

func TestGroupMembers(t *testing.T) {
	var many []fakeUser
	var manyEmails []string
	for i := range 5 {
		many = append(many, fakeUser{fmt.Sprintf("user%d@example.com", i), true})
		manyEmails = append(manyEmails, fmt.Sprintf("user%d@example.com", i))
	}
	groups := map[string][]fakeUser{
		"headscale-admin": {
			{"alice@example.com", true},
			{"bob@example.com", false}, // inactive
		},
		"headscale-empty": nil,
		"headscale-many":  many, // three pages
		"headscale":       {{"carol@example.com", true}},
		"HEADSCALE-upper": {{"carol@example.com", true}},
		"staff-headscale": {{"carol@example.com", true}},
	}
	want := map[string][]string{
		"headscale-admin": {"alice@example.com"},
		"headscale-empty": {},
		"headscale-many":  manyEmails,
	}

	for _, ignoreFilters := range []bool{false, true} {
		t.Run(fmt.Sprintf("ignoreFilters=%v", ignoreFilters), func(t *testing.T) {
			client := newTestClient(t, fakeAuthentik{groups: groups, ignoreFilters: ignoreFilters}, testToken)

			got, err := client.GroupMembers(t.Context(), "headscale-")

			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("GroupMembers() = %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestGroupMembersFailsOnAnInvalidToken(t *testing.T) {
	client := newTestClient(t, fakeAuthentik{}, "wrong")

	_, err := client.GroupMembers(t.Context(), "headscale-")

	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized") {
		t.Errorf("error %v, want 401", err)
	}
}

func TestListRejectsPaginationLoops(t *testing.T) {
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results": [], "pagination": {"next": 1}}`))
	}), testToken)

	_, err := client.GroupMembers(t.Context(), "headscale-")

	if err == nil || !strings.Contains(err.Error(), "points back to page 1") {
		t.Errorf("error %v, want a pagination loop error", err)
	}
}

func TestMembersWithSubgroupsIncludesTheGroupsBelow(t *testing.T) {
	groups := map[string][]fakeUser{
		"Headscale":        {{"alice@example.com", true}},
		"headscale":        {{"bob@example.com", true}, {"carol@example.com", false}},
		"headscale-admins": {{"dave@example.com", true}, {"bob@example.com", true}},
		"headscale-ops":    {{"erin@example.com", true}, {"", true}},
		"other":            {{"frank@example.com", true}},
	}
	parents := map[string][]string{
		"headscale-admins": {"headscale"},
		"headscale-ops":    {"headscale-admins"},
		"other":            {"Headscale"},
	}
	want := []string{"bob@example.com", "dave@example.com", "erin@example.com"}
	for _, ignoreFilters := range []bool{false, true} {
		for _, singleParent := range []bool{false, true} {
			t.Run(fmt.Sprintf("ignoreFilters=%v,singleParent=%v", ignoreFilters, singleParent), func(t *testing.T) {
				fake := fakeAuthentik{groups: groups, parents: parents, singleParent: singleParent, ignoreFilters: ignoreFilters}
				client := newTestClient(t, fake, testToken)

				got, err := client.MembersWithSubgroups(t.Context(), "headscale")

				if err != nil || !slices.Equal(got, want) {
					t.Errorf("MembersWithSubgroups() = %v, %v; want %v", got, err, want)
				}
			})
		}
	}
}

func TestMembersWithSubgroupsFollowsSeveralParentsAndStopsAtCycles(t *testing.T) {
	groups := map[string][]fakeUser{
		"headscale": {{"alice@example.com", true}},
		"a":         {{"bob@example.com", true}},
		"b":         {{"carol@example.com", true}},
		"outside":   {{"dave@example.com", true}},
	}
	parents := map[string][]string{
		"a":         {"outside", "headscale"},
		"b":         {"a"},
		"headscale": {"b"},
	}
	client := newTestClient(t, fakeAuthentik{groups: groups, parents: parents}, testToken)

	got, err := client.MembersWithSubgroups(t.Context(), "headscale")

	if want := []string{"alice@example.com", "bob@example.com", "carol@example.com"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("MembersWithSubgroups() = %v, %v; want %v", got, err, want)
	}
}

func TestMembersWithSubgroupsFailsForAMissingGroup(t *testing.T) {
	client := newTestClient(t, fakeAuthentik{groups: map[string][]fakeUser{"headscale-admin": nil}}, testToken)

	_, err := client.MembersWithSubgroups(t.Context(), "headscale")

	if err == nil || !strings.Contains(err.Error(), `group "headscale" not found in Authentik`) {
		t.Errorf("error %v, want the group not found", err)
	}
}

func TestMembersWithSubgroupsFailsWhenASubgroupCantBeRead(t *testing.T) {
	fake := fakeAuthentik{
		groups:  map[string][]fakeUser{"headscale": {{"alice@example.com", true}}, "headscale-ops": {{"bob@example.com", true}}},
		parents: map[string][]string{"headscale-ops": {"headscale"}},
	}
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("groups_by_name") == "headscale-ops" {
			http.Error(w, "database unavailable", http.StatusInternalServerError)
			return
		}
		fake.ServeHTTP(w, r)
	}), testToken)

	if got, err := client.MembersWithSubgroups(t.Context(), "headscale"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("MembersWithSubgroups() = %v, %v; want the failure", got, err)
	}
}

func TestMembersWithSubgroupsMatchesTheGroupNameExactly(t *testing.T) {
	groups := map[string][]fakeUser{"Headscale": {{"alice@example.com", true}}, "headscale": {{"bob@example.com", true}}}
	client := newTestClient(t, fakeAuthentik{groups: groups}, testToken)

	for name, want := range map[string]string{"Headscale": "alice@example.com", "headscale": "bob@example.com"} {
		if got, err := client.MembersWithSubgroups(t.Context(), name); err != nil || !slices.Equal(got, []string{want}) {
			t.Errorf("MembersWithSubgroups(%q) = %v, %v; want [%s]", name, got, err, want)
		}
	}
}
