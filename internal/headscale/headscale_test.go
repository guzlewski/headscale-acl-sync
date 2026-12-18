package headscale

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"
)

type fakeHeadscale struct {
	policy  string
	expired []string
}

const nodesJSON = `{"nodes": [
	{"id": "1", "name": "Alice-Laptop", "givenName": "alice-laptop", "ipAddresses": ["100.64.0.1"],
	 "user": {"id": "1", "name": "alice", "email": "alice@example.com", "provider": "oidc", "providerId": "https://auth/1"},
	 "expiry": null, "createdAt": "2026-12-01T10:00:00Z", "online": true, "tags": []},
	{"id": "18446744073709551615", "name": "router", "givenName": "router",
	 "user": {"id": "2147455555", "name": "tagged-devices", "email": "", "provider": ""},
	 "expiry": "2027-01-01T00:00:00Z", "tags": ["tag:router"]}
]}`

const usersJSON = `{"users": [
	{"id": "1", "name": "alice", "createdAt": "2026-12-01T10:00:00Z", "displayName": "Alice", "email": "alice@example.com",
	 "providerId": "https://auth/1", "provider": "oidc", "profilePicUrl": ""},
	{"id": "2", "name": "admin", "email": "", "providerId": "", "provider": "cli"}
]}`

const preAuthKeysJSON = `{"preAuthKeys": [
	{"user": {"id": "1", "name": "alice", "email": "alice@example.com", "providerId": "https://auth/1", "provider": "oidc"},
	 "id": "7", "key": "hskey-auth-abc-***", "reusable": true, "ephemeral": false, "used": false,
	 "expiration": "2027-01-01T00:00:00Z", "createdAt": "2026-12-01T10:00:00Z", "aclTags": []},
	{"id": "8", "key": "hskey-auth-def-***", "reusable": false, "used": true, "aclTags": ["tag:ci"]}
]}`

func (f *fakeHeadscale) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer api-key" {
		http.Error(w, "invalid key", http.StatusUnauthorized)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/node":
		_, _ = w.Write([]byte(nodesJSON))
	case "GET /api/v1/preauthkey":
		_, _ = w.Write([]byte(preAuthKeysJSON))
	case "POST /api/v1/preauthkey/expire":
		var body struct{ ID string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.expired = append(f.expired, "key "+body.ID)
		_, _ = w.Write([]byte(`{}`))
	case "GET /api/v1/user":
		_, _ = w.Write([]byte(usersJSON))
	case "POST /api/v1/node/42/expire":
		f.expired = append(f.expired, "42")
		_, _ = w.Write([]byte(`{"node": {"id": "42"}}`))
	case "GET /api/v1/policy":
		_ = json.NewEncoder(w).Encode(map[string]string{"policy": f.policy, "updatedAt": "2026-12-17T12:00:00Z"})
	case "PUT /api/v1/policy":
		var body struct{ Policy string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.policy = body.Policy
		_ = json.NewEncoder(w).Encode(map[string]string{"policy": f.policy})
	default:
		http.NotFound(w, r)
	}
}

func newTestClient(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return New(base, "api-key")
}

func TestPolicyRoundTrip(t *testing.T) {
	fake := &fakeHeadscale{policy: `{"groups": {}}`}
	client := newTestClient(t, fake)

	got, err := client.Policy(t.Context())
	if err != nil || got != `{"groups": {}}` {
		t.Fatalf("Policy() = %q, %v", got, err)
	}
	if err := client.SetPolicy(t.Context(), "// new\n{}"); err != nil {
		t.Fatal(err)
	}
	if fake.policy != "// new\n{}" {
		t.Errorf("policy written: %q", fake.policy)
	}
}

func TestNodesDecodesHeadscaleJSON(t *testing.T) {
	client := newTestClient(t, &fakeHeadscale{})

	got, err := client.Nodes(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	expiry := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	want := []Node{
		{ID: 1, GivenName: "alice-laptop", Tags: []string{}, User: User{Name: "alice", Email: "alice@example.com", Provider: "oidc", ProviderID: "https://auth/1"}},
		{ID: 18446744073709551615, GivenName: "router", Tags: []string{"tag:router"}, Expiry: &expiry, User: User{Name: "tagged-devices"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Nodes() = %+v\nwant %+v", got, want)
	}
}

func TestUsersDecodesHeadscaleJSON(t *testing.T) {
	client := newTestClient(t, &fakeHeadscale{})

	got, err := client.Users(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	want := []User{
		{Name: "alice", Email: "alice@example.com", Provider: "oidc", ProviderID: "https://auth/1"},
		{Name: "admin", Provider: "cli"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Users() = %+v\nwant %+v", got, want)
	}
}

func TestExpireNode(t *testing.T) {
	fake := &fakeHeadscale{}
	client := newTestClient(t, fake)

	if err := client.ExpireNode(t.Context(), 42); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.expired, []string{"42"}) {
		t.Errorf("expired %q, want node 42", fake.expired)
	}
}

func TestPreAuthKeysDecodesHeadscaleJSON(t *testing.T) {
	client := newTestClient(t, &fakeHeadscale{})

	got, err := client.PreAuthKeys(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	expiration := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	want := []PreAuthKey{
		{ID: 7, User: &User{Name: "alice", Email: "alice@example.com", Provider: "oidc", ProviderID: "https://auth/1"},
			Reusable: true, Expiration: &expiration, Tags: []string{}},
		{ID: 8, Used: true, Tags: []string{"tag:ci"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PreAuthKeys() = %+v\nwant %+v", got, want)
	}
}

func TestExpirePreAuthKey(t *testing.T) {
	fake := &fakeHeadscale{}
	client := newTestClient(t, fake)

	if err := client.ExpirePreAuthKey(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.expired, []string{"key 7"}) {
		t.Errorf("expired %q, want key 7", fake.expired)
	}
}

func TestPreAuthKeyUsable(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		key  PreAuthKey
		want bool
	}{
		{"unused, no expiration", PreAuthKey{}, true},
		{"used once", PreAuthKey{Used: true}, false},
		{"reusable and used", PreAuthKey{Reusable: true, Used: true}, true},
		{"expires later", PreAuthKey{Expiration: new(now.Add(time.Minute))}, true},
		{"expires now", PreAuthKey{Expiration: new(now)}, false},
		{"zero expiration, which Headscale treats as passed", PreAuthKey{Expiration: new(time.Time{})}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.key.Usable(now); got != tt.want {
				t.Errorf("Usable() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNodeExpired(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name   string
		expiry *time.Time
		want   bool
	}{
		{"no expiry", nil, false},
		{"zero time, which Headscale treats as no expiry", new(time.Time{}), false},
		{"in the future", new(now.Add(time.Minute)), false},
		{"now", new(now), true},
		{"in the past", new(now.Add(-time.Minute)), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (Node{Expiry: tt.expiry}).Expired(now); got != tt.want {
				t.Errorf("Expired() = %v, want %v", got, tt.want)
			}
		})
	}
}
