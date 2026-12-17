// Package headscale reads users and the policy from Headscale and writes the policy.
package headscale

import (
	"context"
	"net/url"

	"github.com/guzlewski/headscale-acl-sync/internal/api"
)

type Client struct{ api *api.Client }

func New(baseURL *url.URL, apiKey string) *Client {
	return &Client{api.New(baseURL.JoinPath("api/v1"), apiKey)}
}

func (c *Client) UserEmails(ctx context.Context) ([]string, error) {
	var resp struct {
		Users []struct {
			Email string `json:"email"`
		} `json:"users"`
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
