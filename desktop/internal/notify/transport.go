// Package notify turns the game app's log into Telegram notifications: a
// summary every 15 minutes and instant alerts for faults someone on site
// can fix quickly. It runs in its own process (cmd/fosmnotify), only reads
// the app's log, and assumes the network is lossy: every message goes
// through a persistent outbox with retries, backoff and catch-up batching.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Sender delivers one message to one destination.
type Sender interface {
	// Name identifies the destination in logs without revealing secrets.
	Name() string
	Send(ctx context.Context, title, body string) error
}

// PermanentError means retrying can't help (bad token, unknown chat).
type PermanentError struct{ Err error }

func (e PermanentError) Error() string { return "permanent: " + e.Err.Error() }
func (e PermanentError) Unwrap() error { return e.Err }

// RetryAfterError asks the caller to wait before the next attempt.
type RetryAfterError struct {
	Err   error
	After time.Duration
}

func (e RetryAfterError) Error() string { return fmt.Sprintf("%v (retry after %v)", e.Err, e.After) }
func (e RetryAfterError) Unwrap() error { return e.Err }

// NewSenders parses one notification URL into one sender per destination:
//
//	tgram://<bot-token>/<chat-id>[/<chat-id>...]   Telegram Bot API (Apprise syntax)
//	http(s)://host/notify/<key>                    an Apprise API server
//
// A Telegram URL with several chats becomes several senders, so a failure
// for one chat is retried without re-sending to the others.
func NewSenders(raw string, client *http.Client) ([]Sender, error) {
	if client == nil {
		client = NewHTTPClient()
	}
	switch {
	case strings.HasPrefix(raw, "tgram://"):
		parts := strings.Split(strings.Trim(strings.TrimPrefix(raw, "tgram://"), "/"), "/")
		if len(parts) < 2 || parts[0] == "" {
			return nil, errors.New("tgram:// URL needs a bot token and at least one chat id")
		}
		var out []Sender
		for _, chat := range parts[1:] {
			if chat = strings.TrimSpace(chat); chat != "" {
				out = append(out, &Telegram{Token: parts[0], Chat: chat, Client: client})
			}
		}
		return out, nil
	case strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://"):
		if _, err := url.Parse(raw); err != nil {
			return nil, err
		}
		return []Sender{&AppriseAPI{URL: raw, Client: client}}, nil
	}
	return nil, fmt.Errorf("unsupported notification URL scheme (use tgram:// or an Apprise API http(s):// URL)")
}

// NewHTTPClient is tuned for a flaky venue network: short timeouts, and no
// pooled connections, so every attempt starts on a fresh connection (a
// pooled one may have silently died when the Wi-Fi dropped).
func NewHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	tr.TLSHandshakeTimeout = 10 * time.Second
	tr.ResponseHeaderTimeout = 15 * time.Second
	return &http.Client{Timeout: 20 * time.Second, Transport: tr}
}

// Telegram sends through the Bot API.
type Telegram struct {
	Token  string
	Chat   string
	Client *http.Client
	// APIBase defaults to https://api.telegram.org (tests override it).
	APIBase string
}

func (t *Telegram) Name() string { return "telegram:" + t.Chat }

func (t *Telegram) Send(ctx context.Context, title, body string) error {
	base := t.APIBase
	if base == "" {
		base = "https://api.telegram.org"
	}
	text := body
	if title != "" {
		text = title + "\n" + body
	}
	if len(text) > 4000 { // Telegram's limit is 4096
		text = text[:3990] + "\n…"
	}
	form := url.Values{"chat_id": {t.Chat}, "text": {text}, "disable_web_page_preview": {"true"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/bot"+t.Token+"/sendMessage",
		strings.NewReader(form.Encode()))
	if err != nil {
		return PermanentError{err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.Client.Do(req)
	if err != nil {
		return redact(err, t.Token) // network trouble: retry
	}
	defer resp.Body.Close()
	var r struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(b, &r)
	switch {
	case resp.StatusCode == http.StatusOK && r.OK:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests:
		return RetryAfterError{fmt.Errorf("telegram rate limit: %s", r.Description), time.Duration(max(r.Parameters.RetryAfter, 1)) * time.Second}
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return PermanentError{fmt.Errorf("telegram HTTP %d: %s", resp.StatusCode, r.Description)}
	default:
		return fmt.Errorf("telegram HTTP %d: %s", resp.StatusCode, r.Description)
	}
}

// AppriseAPI posts to an Apprise API server's /notify endpoint.
type AppriseAPI struct {
	URL    string
	Client *http.Client
}

func (a *AppriseAPI) Name() string {
	u, err := url.Parse(a.URL)
	if err != nil {
		return "apprise-api"
	}
	return "apprise-api:" + u.Host
}

func (a *AppriseAPI) Send(ctx context.Context, title, body string) error {
	payload, _ := json.Marshal(map[string]string{"title": title, "body": body, "type": "info"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.URL, strings.NewReader(string(payload)))
	if err != nil {
		return PermanentError{err}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests:
		return RetryAfterError{errors.New("apprise rate limit"), 30 * time.Second}
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
		return PermanentError{fmt.Errorf("apprise HTTP %d", resp.StatusCode)}
	default:
		return fmt.Errorf("apprise HTTP %d", resp.StatusCode)
	}
}

// Stdout prints messages instead of sending them (-dry-run).
type Stdout struct{ W io.Writer }

func (s Stdout) Name() string { return "stdout" }
func (s Stdout) Send(_ context.Context, title, body string) error {
	_, err := fmt.Fprintf(s.W, "──── %s\n%s\n\n", title, body)
	return err
}

// redact removes a secret from an error message (URL errors include it).
func redact(err error, secret string) error {
	if secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "<token>"))
}
