package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config is ~/.config/fosmfrenzy/notify.json. It holds secrets (the bot
// token), so it should be readable by its owner only.
type Config struct {
	// URLs are Apprise-style notification URLs: tgram://<bot-token>/<chat-id>
	// or an Apprise API http(s)://host/notify/<key> endpoint.
	URLs []string `json:"urls"`
	// Prefix starts every message title (default "[FF]").
	Prefix string `json:"prefix"`
	// SummaryMinutes is the summary interval (default 15).
	SummaryMinutes int `json:"summary_minutes"`
}

// ConfigPath is where the config lives.
func ConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "notify.json"
	}
	return filepath.Join(dir, "fosmfrenzy", "notify.json")
}

// LoadConfig reads the config; $FOSM_NOTIFY_URLS (space or comma
// separated) replaces its URLs. warning is non-empty if the file's
// permissions expose the token.
func LoadConfig(path string) (cfg Config, warning string, err error) {
	cfg = Config{Prefix: "[FF]", SummaryMinutes: 15}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	case err != nil:
		return cfg, "", err
	default:
		if err := json.Unmarshal(b, &cfg); err != nil {
			return cfg, "", fmt.Errorf("%s: %w", path, err)
		}
		if info, statErr := os.Stat(path); statErr == nil && info.Mode().Perm()&0o077 != 0 {
			warning = fmt.Sprintf("%s is readable by other users; chmod 600 it (it holds the bot token)", path)
		}
	}
	if env := os.Getenv("FOSM_NOTIFY_URLS"); env != "" {
		cfg.URLs = strings.FieldsFunc(env, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })
	}
	if cfg.SummaryMinutes <= 0 {
		cfg.SummaryMinutes = 15
	}
	return cfg, warning, nil
}

// SummaryEvery is the summary interval.
func (c Config) SummaryEvery() time.Duration { return time.Duration(c.SummaryMinutes) * time.Minute }
