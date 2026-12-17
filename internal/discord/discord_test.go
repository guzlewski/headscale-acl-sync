package discord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const testToken = "secret-webhook-token"

func newTestWebhook(t *testing.T, handler http.HandlerFunc) *Webhook {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return New(server.URL + "/api/webhooks/1/" + testToken)
}

func TestNotifyPostsTheLinesInACodeBlockWithoutMentions(t *testing.T) {
	var got struct {
		Content         string              `json:"content"`
		AllowedMentions map[string][]string `json:"allowed_mentions"`
	}
	webhook := newTestWebhook(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s with Content-Type %q, want a JSON POST", r.Method, r.Header.Get("Content-Type"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	})

	err := webhook.Notify(t.Context(), []string{"Node a of @everyone joined.", "Node `b` joined.", "Node c\nNode d\u202e joined."})

	if err != nil {
		t.Fatal(err)
	}
	if want := "```\nNode a of @everyone joined.\nNode 'b' joined.\nNode cNode d joined.\n```"; got.Content != want {
		t.Errorf("content %q, want %q", got.Content, want)
	}
	if parse, ok := got.AllowedMentions["parse"]; !ok || len(parse) != 0 {
		t.Errorf("allowed_mentions %v, want no mentions parsed", got.AllowedMentions)
	}
}

func TestContentDropsTheLinesThatDontFit(t *testing.T) {
	line := strings.Repeat("x", 9)

	got := content(slices.Repeat([]string{line}, 300))

	if kept := strings.Count(got, line); kept != 196 || !strings.HasSuffix(got, "\n... and 104 more, see the logs\n```") {
		t.Errorf("content keeps %d lines, want 196 and the count of the rest:\n%s", kept, got)
	}
}

func TestContentFitsDiscordsLimit(t *testing.T) {
	for size := 1; size <= 60; size++ {
		if got := content(slices.Repeat([]string{strings.Repeat("x", size)}, 500)); len(got) > 2000 {
			t.Errorf("lines of %d bytes give %d bytes, more than Discord's 2000", size, len(got))
		}
	}
}

func TestErrorsIncludeTheStartOfDiscordsReplyButNotTheToken(t *testing.T) {
	webhook := newTestWebhook(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Unknown Webhook"+strings.Repeat("x", 2048), http.StatusNotFound)
	})

	err := webhook.Notify(t.Context(), []string{"x"})

	if err == nil {
		t.Fatal("no error")
	}
	if msg := err.Error(); !strings.Contains(msg, "404 Not Found") || !strings.Contains(msg, "Unknown Webhook") ||
		len(msg) > maxErrorBytes+100 || strings.Contains(msg, testToken) {
		t.Errorf("error %q, want the status and the start of Discord's reply, without the token", msg)
	}
}

func TestUnreachableErrorsNeverIncludeTheToken(t *testing.T) {
	err := New("http://127.0.0.1:1/api/webhooks/1/"+testToken).Notify(t.Context(), []string{"x"})

	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("error %v, want one without the token", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	webhook := newTestWebhook(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})

	err := webhook.Notify(t.Context(), []string{"x"})

	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("error %v, want the redirect status", err)
	}
}
