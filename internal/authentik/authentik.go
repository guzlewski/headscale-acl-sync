// Package authentik reads group members from Authentik.
package authentik

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/guzlewski/headscale-acl-sync/internal/api"
)

const pageSize = 100

type Client struct{ api *api.Client }

func New(baseURL *url.URL, token string) *Client {
	return &Client{api.New(baseURL.JoinPath("api/v3"), token)}
}

// Group holds its direct members, read in one query with the group, so the list can't shift while it's
// read, as a paginated list of users can.
type Group struct {
	PK      string   `json:"pk"`
	Name    string   `json:"name"`
	Parents []string `json:"parents"`
	Users   []User   `json:"users_obj"`
}

type User struct {
	Member
	IsActive bool `json:"is_active"`
}

// Member is an active user. UID is the default subject of their OIDC tokens.
type Member struct {
	UID      string `json:"uid"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

// GroupMembers picks the groups whose names start with prefix, case-sensitively, and keys their members
// by the rest of the name.
func GroupMembers(groups []Group, prefix string) map[string][]Member {
	members := map[string][]Member{}
	for _, g := range groups {
		if suffix, ok := strings.CutPrefix(g.Name, prefix); ok {
			members[suffix] = activeMembers(g)
		}
	}
	return members
}

// MembersWithSubgroups counts members of child groups, as Authentik's group bindings do. Unlike
// GroupMembers, it fails for a missing group: its caller acts on everyone who isn't a member.
func MembersWithSubgroups(groups []Group, name string) ([]Member, error) {
	tree := subtree(groups, name)
	if tree == nil {
		return nil, fmt.Errorf("group %q not found in Authentik", name)
	}
	var all []Member
	for _, g := range tree {
		all = append(all, activeMembers(g)...)
	}
	slices.SortFunc(all, func(a, b Member) int { return cmp.Compare(a.UID, b.UID) })
	return slices.Compact(all), nil
}

func activeMembers(g Group) []Member {
	members := []Member{}
	for _, u := range g.Users {
		if u.IsActive {
			members = append(members, u.Member)
		}
	}
	return members
}

func subtree(groups []Group, name string) []Group {
	children := map[string][]Group{}
	var tree []Group
	for _, g := range groups {
		for _, parent := range g.Parents {
			children[parent] = append(children[parent], g)
		}
		if g.Name == name {
			tree = []Group{g}
		}
	}
	if tree == nil {
		return nil
	}
	seen := map[string]bool{tree[0].PK: true}
	for i := 0; i < len(tree); i++ {
		for _, child := range children[tree[i].PK] {
			if !seen[child.PK] {
				seen[child.PK] = true
				tree = append(tree, child)
			}
		}
	}
	return tree
}

func (c *Client) Groups(ctx context.Context) ([]Group, error) {
	query := url.Values{"include_users": {"true"}, "page_size": {strconv.Itoa(pageSize)}}
	var all []Group
	count := 0
	for page := 1; page != 0; {
		query.Set("page", strconv.Itoa(page))
		var resp struct {
			Results    []Group `json:"results"`
			Pagination struct {
				Next  int `json:"next"`
				Count int `json:"count"`
			} `json:"pagination"`
		}
		if err := c.api.Get(ctx, "core/groups/", query, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Results...)
		if page == 1 {
			count = resp.Pagination.Count
		}
		if next := resp.Pagination.Next; next != 0 && next <= page {
			return nil, fmt.Errorf("core/groups/: page %d points back to page %d", page, next)
		}
		page = resp.Pagination.Next
	}
	// A group removed between two pages moves an unread group onto a page that was already read.
	if len(all) != count {
		return nil, fmt.Errorf("core/groups/: read %d of %d groups, the list changed while it was read", len(all), count)
	}
	// Without its members, a group would look empty and cut off everyone in it.
	for _, g := range all {
		if g.Users == nil {
			return nil, fmt.Errorf("core/groups/: group %q came without its members", g.Name)
		}
	}
	return all, nil
}
