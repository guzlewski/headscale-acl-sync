// Package discord posts messages to a Discord webhook.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	requestTimeout = 10 * time.Second
	// maxContent is Discord's limit in characters; counting bytes stays below it.
	maxContent    = 2000
	maxErrorBytes = 512
	fence         = "```"
	moreFormat    = "... and %d more, see the logs"
)

type Webhook struct {
	url    string
	client *http.Client
}

func New(webhookURL string) *Webhook {
	return &Webhook{
		url: webhookURL,
		client: &http.Client{
			Timeout: requestTimeout,
			// A redirect could send the token in the URL to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Errors never include the URL: its token lets anyone post.
func (w *Webhook) Notify(ctx context.Context, lines []string) error {
	body, err := json.Marshal(map[string]any{
		"content":          content(lines),
		"allowed_mentions": map[string][]string{"parse": {}},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("the Discord webhook URL is invalid")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := w.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("posting to the Discord webhook: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		return fmt.Errorf("posting to the Discord webhook: %s: %q", resp.Status, bytes.TrimSpace(msg))
	}
	return nil
}

// A code block keeps names from adding formatting or links.
func content(lines []string) string {
	budget := maxContent - len(fence+"\n\n"+fence) - len(fmt.Sprintf(moreFormat, len(lines)))
	var kept []string
	for _, line := range lines {
		line = strings.Map(plain, line)
		budget -= len(line) + 1
		if budget < 0 {
			break
		}
		kept = append(kept, line)
	}
	if dropped := len(lines) - len(kept); dropped > 0 {
		kept = append(kept, fmt.Sprintf(moreFormat, dropped))
	}
	return fence + "\n" + strings.Join(kept, "\n") + "\n" + fence
}

// plain keeps a name from closing the code block, starting a line of its own, or hiding text.
func plain(r rune) rune {
	switch {
	case r == '`':
		return '\''
	case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
		return -1
	}
	return r
}
