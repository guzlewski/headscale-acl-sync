package headscale

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

type fakeHeadscale struct {
	policy string
}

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
