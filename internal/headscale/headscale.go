// Package headscale is a client for the Headscale API.
package headscale

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/guzlewski/headscale-acl-sync/internal/api"
)

type Client struct{ api *api.Client }

func New(baseURL *url.URL, apiKey string) *Client {
	return &Client{api.New(baseURL.JoinPath("api/v1"), apiKey)}
}

type Node struct {
	ID        uint64     `json:"id,string"`
	GivenName string     `json:"givenName"`
	Tags      []string   `json:"tags"`
	Expiry    *time.Time `json:"expiry"`
	User      User       `json:"user"`
}

type User struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Provider string `json:"provider"`
}

// Expired treats the zero time like no expiry, as Headscale does.
func (n Node) Expired(now time.Time) bool {
	return n.Expiry != nil && !n.Expiry.IsZero() && !n.Expiry.After(now)
}

func (c *Client) UserEmails(ctx context.Context) ([]string, error) {
	var resp struct {
		Users []User `json:"users"`
	}
	if err := c.api.Get(ctx, "user", nil, &resp); err != nil {
		return nil, err
	}
	var emails []string
	for _, user := range resp.Users {
		if user.Email != "" {
			emails = append(emails, user.Email)
		}
	}
	return emails, nil
}

func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	var resp struct {
		Nodes []Node `json:"nodes"`
	}
	err := c.api.Get(ctx, "node", nil, &resp)
	return resp.Nodes, err
}

func (c *Client) ExpireNode(ctx context.Context, id uint64) error {
	return c.api.Post(ctx, "node/"+strconv.FormatUint(id, 10)+"/expire")
}

func (c *Client) Policy(ctx context.Context) (string, error) {
	var resp struct {
		Policy string `json:"policy"`
	}
	err := c.api.Get(ctx, "policy", nil, &resp)
	return resp.Policy, err
}

func (c *Client) SetPolicy(ctx context.Context, policy string) error {
	return c.api.Put(ctx, "policy", map[string]string{"policy": policy})
}
