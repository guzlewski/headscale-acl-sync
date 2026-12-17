// Package authentik reads group members from Authentik.
package authentik

import (
	"context"
	"fmt"
	"maps"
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

type group struct {
	PK      string   `json:"pk"`
	Name    string   `json:"name"`
	Parent  string   `json:"parent"` // Authentik 2025.10; later versions allow several parents
	Parents []string `json:"parents"`
}

type user struct {
	Email    string   `json:"email"`
	IsActive bool     `json:"is_active"`
	GroupPKs []string `json:"groups"`
}

// GroupMembers checks the query filters again on the results: Authentik ignores unknown query
// parameters, so a renamed filter would otherwise put every user into every group.
func (c *Client) GroupMembers(ctx context.Context, prefix string) (map[string][]string, error) {
	groups, err := c.groups(ctx)
	if err != nil {
		return nil, err
	}
	members := map[string][]string{}
	for _, g := range groups {
		if !strings.HasPrefix(g.Name, prefix) {
			continue
		}
		if members[g.Name], err = c.members(ctx, g); err != nil {
			return nil, err
		}
	}
	return members, nil
}

// MembersWithSubgroups counts members of child groups, as Authentik's group bindings do. Unlike
// GroupMembers, it fails for a missing group: its caller acts on everyone who isn't a member.
func (c *Client) MembersWithSubgroups(ctx context.Context, name string) ([]string, error) {
	groups, err := c.groups(ctx)
	if err != nil {
		return nil, err
	}
	tree := subtree(groups, name)
	if tree == nil {
		return nil, fmt.Errorf("group %q not found in Authentik", name)
	}
	var emails []string
	for _, g := range tree {
		members, err := c.members(ctx, g)
		if err != nil {
			return nil, err
		}
		emails = append(emails, members...)
	}
	slices.Sort(emails)
	return slices.Compact(emails), nil
}

func subtree(groups []group, name string) []group {
	children := map[string][]group{}
	var tree []group
	for _, g := range groups {
		for _, parent := range g.Parents {
			children[parent] = append(children[parent], g)
		}
		if g.Parent != "" {
			children[g.Parent] = append(children[g.Parent], g)
		}
		if g.Name == name {
			tree = []group{g}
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

func (c *Client) groups(ctx context.Context) ([]group, error) {
	return list[group](ctx, c.api, "core/groups/", url.Values{"include_users": {"false"}})
}

func (c *Client) members(ctx context.Context, g group) ([]string, error) {
	users, err := list[user](ctx, c.api, "core/users/", url.Values{
		"groups_by_name": {g.Name},
		"is_active":      {"true"},
	})
	if err != nil {
		return nil, err
	}
	emails := []string{}
	for _, u := range users {
		if u.IsActive && u.Email != "" && slices.Contains(u.GroupPKs, g.PK) {
			emails = append(emails, u.Email)
		}
	}
	return emails, nil
}

func list[T any](ctx context.Context, client *api.Client, path string, filters url.Values) ([]T, error) {
	query := url.Values{"page_size": {strconv.Itoa(pageSize)}}
	maps.Copy(query, filters)
	var all []T
	for page := 1; page != 0; {
		query.Set("page", strconv.Itoa(page))
		var resp struct {
			Results    []T `json:"results"`
			Pagination struct {
				Next int `json:"next"`
			} `json:"pagination"`
		}
		if err := client.Get(ctx, path, query, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Results...)
		if next := resp.Pagination.Next; next != 0 && next <= page {
			return nil, fmt.Errorf("%s: page %d points back to page %d", path, page, next)
		}
		page = resp.Pagination.Next
	}
	return all, nil
}
