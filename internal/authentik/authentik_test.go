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

func member(username string) Member {
	return Member{UID: username + "-uid", Username: username, Email: username + "@example.com"}
}

func active(username string) User   { return User{Member: member(username), IsActive: true} }
func inactive(username string) User { return User{Member: member(username)} }

func group(name string, users ...User) Group {
	return Group{PK: "pk-" + name, Name: name, Parents: []string{}, Users: append([]User{}, users...)}
}

func child(g Group, parents ...string) Group {
	for _, parent := range parents {
		g.Parents = append(g.Parents, "pk-"+parent)
	}
	return g
}

// fakeAuthentik serves the groups two per page, so the list spans several pages, and sends their
// members only when asked to, as Authentik does with include_users.
type fakeAuthentik map[string]Group

func (f fakeAuthentik) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	if r.URL.Path != "/api/v3/core/groups/" {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	var results []Group
	for _, name := range slices.Sorted(maps.Keys(f)) {
		g := f[name]
		if query.Get("include_users") != "true" {
			g.Users = nil
		}
		results = append(results, g)
	}
	page, _ := strconv.Atoi(query.Get("page"))
	start := min((page-1)*2, len(results))
	end := min(start+2, len(results))
	next := 0
	if end < len(results) {
		next = page + 1
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results[start:end], "pagination": map[string]any{"next": next, "count": len(results)}})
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

func TestGroupsReadsEveryPageWithTheMembers(t *testing.T) {
	fake := fakeAuthentik{}
	for _, g := range []Group{
		group("a", active("alice"), inactive("bob")),
		child(group("b"), "a"),
		group("c", active("carol")),
		group("d"),
		group("e", active("erin")),
	} {
		fake[g.Name] = g
	}
	client := newTestClient(t, fake, testToken)

	got, err := client.Groups(t.Context())

	if want := slices.Collect(maps.Values(fake)); err != nil || !reflect.DeepEqual(sortedByName(got), sortedByName(want)) {
		t.Errorf("Groups() = %v, %v; want %v", got, err, want)
	}
}

func sortedByName(groups []Group) []Group {
	return slices.SortedFunc(slices.Values(groups), func(a, b Group) int { return strings.Compare(a.Name, b.Name) })
}

func TestGroupsFailsOnAnInvalidToken(t *testing.T) {
	client := newTestClient(t, fakeAuthentik{}, "wrong")

	_, err := client.Groups(t.Context())

	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized") {
		t.Errorf("error %v, want 401", err)
	}
}

func TestGroupsRejectPaginationLoops(t *testing.T) {
	for name, next := range map[string]map[string]int{
		"to itself":          {"1": 1},
		"to an earlier page": {"1": 2, "2": 1},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests++; requests > 10 {
					http.Error(w, "the client keeps paging", http.StatusLoopDetected)
					return
				}
				_, _ = fmt.Fprintf(w, `{"results": [], "pagination": {"next": %d}}`, next[r.URL.Query().Get("page")])
			}), testToken)

			_, err := client.Groups(t.Context())

			if err == nil || !strings.Contains(err.Error(), "points back to page 1") {
				t.Errorf("error %v, want a pagination loop error", err)
			}
		})
	}
}

func TestGroupsFailsWhenTheListChangesWhileItIsRead(t *testing.T) {
	fake := fakeAuthentik{"a": group("a"), "b": group("b"), "c": group("c")}
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.ServeHTTP(w, r)
		if r.URL.Query().Get("page") == "1" {
			delete(fake, "a")
		}
	}), testToken)

	if got, err := client.Groups(t.Context()); err == nil || !strings.Contains(err.Error(), "read 2 of 3 groups") {
		t.Errorf("Groups() = %v, %v; want the change detected", got, err)
	}
}

// Authentik could stop sending members by default or rename the parameter; every group would then look
// empty.
func TestGroupsFailsWhenAGroupComesWithoutItsMembers(t *testing.T) {
	fake := fakeAuthentik{"headscale": group("headscale", active("alice"))}
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.RawQuery = strings.ReplaceAll(r.URL.RawQuery, "include_users=true", "")
		fake.ServeHTTP(w, r)
	}), testToken)

	if _, err := client.Groups(t.Context()); err == nil || !strings.Contains(err.Error(), `group "headscale" came without its members`) {
		t.Errorf("error %v, want the missing members reported", err)
	}
}

func TestGroupMembers(t *testing.T) {
	groups := []Group{
		group("headscale-admin", active("alice"), inactive("bob")),
		group("headscale-empty"),
		group("headscale", active("carol")),
		group("HEADSCALE-upper", active("carol")),
		group("staff-headscale-x", active("carol")),
	}

	got := GroupMembers(groups, "headscale-")

	if want := map[string][]Member{"admin": {member("alice")}, "empty": {}}; !reflect.DeepEqual(got, want) {
		t.Errorf("GroupMembers() = %v, want %v", got, want)
	}
}

func TestMembersWithSubgroupsIncludesTheActiveMembersOfTheGroupsBelow(t *testing.T) {
	groups := []Group{
		group("Headscale", active("alice")),
		group("headscale", active("bob"), inactive("carol")),
		child(group("headscale-admins", active("dave"), active("bob")), "headscale"),
		child(group("headscale-ops", active("erin")), "headscale-admins"),
		child(group("other", active("frank")), "Headscale"),
	}

	got, err := MembersWithSubgroups(groups, "headscale")

	if want := []Member{member("bob"), member("dave"), member("erin")}; err != nil || !slices.Equal(got, want) {
		t.Errorf("MembersWithSubgroups() = %v, %v; want %v", got, err, want)
	}
}

func TestMembersWithSubgroupsFollowsSeveralParentsAndStopsAtCycles(t *testing.T) {
	groups := []Group{
		child(group("headscale", active("alice")), "b"),
		child(group("a", active("bob")), "outside", "headscale"),
		child(group("b", active("carol")), "a"),
		group("outside", active("dave")),
	}

	got, err := MembersWithSubgroups(groups, "headscale")

	if want := []Member{member("alice"), member("bob"), member("carol")}; err != nil || !slices.Equal(got, want) {
		t.Errorf("MembersWithSubgroups() = %v, %v; want %v", got, err, want)
	}
}

func TestMembersWithSubgroupsMatchesTheGroupNameExactly(t *testing.T) {
	groups := []Group{group("Headscale", active("alice")), group("headscale", active("bob"))}

	for name, want := range map[string]string{"Headscale": "alice", "headscale": "bob"} {
		if got, err := MembersWithSubgroups(groups, name); err != nil || !slices.Equal(got, []Member{member(want)}) {
			t.Errorf("MembersWithSubgroups(%q) = %v, %v; want %s", name, got, err, want)
		}
	}
}

func TestMembersWithSubgroupsFailsForAMissingGroup(t *testing.T) {
	_, err := MembersWithSubgroups([]Group{group("headscale-admin")}, "headscale")

	if err == nil || !strings.Contains(err.Error(), `group "headscale" not found in Authentik`) {
		t.Errorf("error %v, want the group not found", err)
	}
}
