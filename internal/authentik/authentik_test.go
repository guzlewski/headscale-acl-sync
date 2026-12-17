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
			results = append(results, map[string]any{"pk": "pk-" + name, "name": name})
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
