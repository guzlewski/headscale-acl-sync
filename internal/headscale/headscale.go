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
	Name       string `json:"name"`
	Email      string `json:"email"`
	Provider   string `json:"provider"`
	ProviderID string `json:"providerId"`
}

// PreAuthKey lets a node join the tailnet without signing in, as User or, with Tags, as a tagged node.
type PreAuthKey struct {
	ID         uint64     `json:"id,string"`
	User       *User      `json:"user"`
	Reusable   bool       `json:"reusable"`
	Used       bool       `json:"used"`
	Expiration *time.Time `json:"expiration"`
	Tags       []string   `json:"aclTags"`
}

// Usable follows the checks Headscale makes when a node registers with the key. Unlike a node's expiry,
// a zero expiration has passed.
func (k PreAuthKey) Usable(now time.Time) bool {
	return (k.Reusable || !k.Used) && (k.Expiration == nil || k.Expiration.After(now))
}

// Expired treats the zero time like no expiry, as Headscale does.
func (n Node) Expired(now time.Time) bool {
	return n.Expiry != nil && !n.Expiry.IsZero() && !n.Expiry.After(now)
}

func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	var resp struct {
		Nodes []Node `json:"nodes"`
	}
	if err := c.api.Get(ctx, "node", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Nodes, nil
}

func (c *Client) Users(ctx context.Context) ([]User, error) {
	var resp struct {
		Users []User `json:"users"`
	}
	if err := c.api.Get(ctx, "user", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Users, nil
}

func (c *Client) ExpireNode(ctx context.Context, id uint64) error {
	return c.api.Post(ctx, "node/"+strconv.FormatUint(id, 10)+"/expire", nil)
}

func (c *Client) PreAuthKeys(ctx context.Context) ([]PreAuthKey, error) {
	var resp struct {
		PreAuthKeys []PreAuthKey `json:"preAuthKeys"`
	}
	if err := c.api.Get(ctx, "preauthkey", nil, &resp); err != nil {
		return nil, err
	}
	return resp.PreAuthKeys, nil
}

func (c *Client) ExpirePreAuthKey(ctx context.Context, id uint64) error {
	return c.api.Post(ctx, "preauthkey/expire", map[string]string{"id": strconv.FormatUint(id, 10)})
}

func (c *Client) Policy(ctx context.Context) (string, error) {
	var resp struct {
		Policy string `json:"policy"`
	}
	if err := c.api.Get(ctx, "policy", nil, &resp); err != nil {
		return "", err
	}
	return resp.Policy, nil
}

func (c *Client) SetPolicy(ctx context.Context, policy string) error {
	return c.api.Put(ctx, "policy", map[string]string{"policy": policy})
}
