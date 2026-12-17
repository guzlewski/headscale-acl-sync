package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL + "/api")
	if err != nil {
		t.Fatal(err)
	}
	return New(base, "secret-token")
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func TestGetSendsTheTokenAndDecodesTheResponse(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got := []string{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization")}
		want := []string{"GET", "/api/users/?a=b", "Bearer secret-token"}
		if !slices.Equal(got, want) {
			t.Errorf("request %q, want %q", got, want)
		}
		writeJSON(w, map[string]string{"answer": "42"})
	})
	var out struct{ Answer string }

	err := client.Get(t.Context(), "users/", url.Values{"a": {"b"}}, &out)

	if err != nil || out.Answer != "42" {
		t.Errorf("answer %q, error %v", out.Answer, err)
	}
}

func TestPutSendsJSON(t *testing.T) {
	client := newTestClient(t, func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got := []string{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(body)}
		want := []string{"PUT", "/api/policy", "Bearer secret-token", "application/json", `{"q":"?"}`}
		if !slices.Equal(got, want) {
			t.Errorf("request %q, want %q", got, want)
		}
	})

	if err := client.Put(t.Context(), "policy", map[string]string{"q": "?"}); err != nil {
		t.Error(err)
	}
}

func TestPostSendsNoBody(t *testing.T) {
	client := newTestClient(t, func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got := []string{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(body)}
		want := []string{"POST", "/api/node/7/expire", "Bearer secret-token", "", ""}
		if !slices.Equal(got, want) {
			t.Errorf("request %q, want %q", got, want)
		}
	})

	if err := client.Post(t.Context(), "node/7/expire"); err != nil {
		t.Error(err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect followed")
	}))
	defer elsewhere.Close()
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	})

	err := client.Get(t.Context(), "user", nil, nil)

	if err == nil || !strings.Contains(err.Error(), "302 Found") {
		t.Errorf("error %v, want 302", err)
	}
}

func TestErrorsIncludeTheStatusAndATruncatedBody(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied"+strings.Repeat("x", 1000), http.StatusForbidden)
	})

	err := client.Get(t.Context(), "user", nil, nil)

	if err == nil {
		t.Fatal("no error")
	}
	if msg := err.Error(); !strings.Contains(msg, `403 Forbidden: "denied`) || len(msg) > maxErrorBytes+200 {
		t.Errorf("error %q, want 403 with at most %d bytes of the body", msg, maxErrorBytes)
	}
}

func TestResponsesAreLimitedInSize(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"policy": strings.Repeat("x", maxResponseBytes)})
	})
	var out struct{ Policy string }

	err := client.Get(t.Context(), "policy", nil, &out)

	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("error %v, want a size limit error", err)
	}
}
