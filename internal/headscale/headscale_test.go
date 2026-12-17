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

func (f *fakeHeadscale) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer api-key" {
		http.Error(w, "invalid key", http.StatusUnauthorized)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/user":
		_, _ = w.Write([]byte(`{"users": [
			{"id": "1", "name": "alice", "email": "alice@example.com"},
			{"id": "2", "name": "cli-user"},
			{"id": "3", "name": "bob", "email": "Bob@Example.com"}
		]}`))
	case "GET /api/v1/node":
		_, _ = w.Write([]byte(nodesJSON))
	case "POST /api/v1/node/7/expire":
		f.expired = append(f.expired, "7")
		_, _ = w.Write([]byte(`{"node": {"id": "7"}}`))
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

func TestUserEmailsSkipsUsersWithoutEmail(t *testing.T) {
	client := newTestClient(t, &fakeHeadscale{})

	got, err := client.UserEmails(t.Context())

	want := []string{"alice@example.com", "Bob@Example.com"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("UserEmails() = %q, %v; want %q", got, err, want)
	}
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
		{ID: 1, GivenName: "alice-laptop", Tags: []string{}, User: User{Name: "alice", Email: "alice@example.com", Provider: "oidc"}},
		{ID: 18446744073709551615, GivenName: "router", Tags: []string{"tag:router"}, Expiry: &expiry, User: User{Name: "tagged-devices"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Nodes() = %+v\nwant %+v", got, want)
	}
}

func TestExpireNode(t *testing.T) {
	fake := &fakeHeadscale{}
	client := newTestClient(t, fake)

	if err := client.ExpireNode(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.expired, []string{"7"}) {
		t.Errorf("expired %q, want node 7", fake.expired)
	}
}

func TestNodeExpired(t *testing.T) {
	now := time.Now()
	at := func(t time.Time) *time.Time { return &t }
	tests := []struct {
		name   string
		expiry *time.Time
		want   bool
	}{
		{"no expiry", nil, false},
		{"zero time, which Headscale treats as no expiry", at(time.Time{}), false},
		{"in the future", at(now.Add(time.Minute)), false},
		{"now", at(now), true},
		{"in the past", at(now.Add(-time.Minute)), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (Node{Expiry: tt.expiry}).Expired(now); got != tt.want {
				t.Errorf("Expired() = %v, want %v", got, tt.want)
			}
		})
	}
}
