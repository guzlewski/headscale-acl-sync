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
	PK   string `json:"pk"`
	Name string `json:"name"`
}

type user struct {
	Email    string   `json:"email"`
	IsActive bool     `json:"is_active"`
	GroupPKs []string `json:"groups"`
}

// GroupMembers checks the query filters again on the results: Authentik ignores unknown query
// parameters, so a renamed filter would otherwise put every user into every group.
func (c *Client) GroupMembers(ctx context.Context, prefix string) (map[string][]string, error) {
	groups, err := list[group](ctx, c.api, "core/groups/", url.Values{"include_users": {"false"}})
	if err != nil {
		return nil, err
	}
	members := map[string][]string{}
	for _, g := range groups {
		if !strings.HasPrefix(g.Name, prefix) {
			continue
		}
		users, err := list[user](ctx, c.api, "core/users/", url.Values{
			"groups_by_name": {g.Name},
			"is_active":      {"true"},
		})
		if err != nil {
			return nil, err
		}
		emails := []string{}
		for _, u := range users {
			if u.IsActive && slices.Contains(u.GroupPKs, g.PK) {
				emails = append(emails, u.Email)
			}
		}
		members[g.Name] = emails
	}
	return members, nil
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
