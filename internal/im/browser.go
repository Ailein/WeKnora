package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// An IM channel can let named senders drive a workspace member's paired local
// browser (BrowserSkill). IM turns run as the workspace's synthetic user, which
// has no browser, so the channel records whose browser it borrows: the member
// who switched the option on. Only senders on the channel's own allowlist get
// the browser; everyone else talking to the bot is unaffected.

const maxBrowserAllowFrom = 50

// ChannelBrowserConfig is the shape of IMChannel.BrowserConfig.
type ChannelBrowserConfig struct {
	Enabled bool `json:"enabled"`
	// AllowFrom lists sender IDs as the platform reports them: WhatsApp phone
	// numbers in international form without "+", Telegram numeric user IDs.
	AllowFrom []string `json:"allow_from"`
	// OwnerUserID is set by the server to the member who enabled the option;
	// requests cannot choose it.
	OwnerUserID string `json:"owner_user_id,omitempty"`
}

// BrowserCapablePlatform reports whether a platform may use the local browser.
// Both identify senders by a stable ID the allowlist can match.
func BrowserCapablePlatform(platform string) bool {
	return platform == string(PlatformWhatsApp) || platform == string(PlatformTelegram)
}

// ParseChannelBrowserConfig reads a stored config; empty or invalid JSON is
// treated as disabled.
func ParseChannelBrowserConfig(raw types.JSON) ChannelBrowserConfig {
	var cfg ChannelBrowserConfig
	if len(raw) == 0 {
		return cfg
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return ChannelBrowserConfig{}
	}
	return cfg
}

// NormalizeBrowserSender puts a sender ID in the form the platform adapters
// report it in, so an allowlist typed as "+60 12-345 6789" still matches.
func NormalizeBrowserSender(platform, id string) string {
	id = strings.TrimSpace(id)
	if platform == string(PlatformWhatsApp) {
		return strings.NewReplacer("+", "", " ", "", "-", "").Replace(id)
	}
	return id
}

// BuildChannelBrowserConfig validates a config submitted by a member and
// returns the JSON to store. ownerUserID is the member saving it. A disabled
// config keeps its allowlist (for re-enabling) but no owner.
func BuildChannelBrowserConfig(platform string, raw types.JSON, ownerUserID string) (types.JSON, error) {
	var in ChannelBrowserConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("browser_config: %w", err)
		}
	}
	out := ChannelBrowserConfig{Enabled: in.Enabled}
	seen := map[string]bool{}
	for _, id := range in.AllowFrom {
		id = NormalizeBrowserSender(platform, id)
		if id == "" || seen[id] {
			continue
		}
		if id == "*" {
			return nil, errors.New("browser_config.allow_from must list senders; \"*\" is not allowed")
		}
		seen[id] = true
		out.AllowFrom = append(out.AllowFrom, id)
	}
	if len(out.AllowFrom) > maxBrowserAllowFrom {
		return nil, fmt.Errorf("browser_config.allow_from has at most %d senders", maxBrowserAllowFrom)
	}
	if out.Enabled {
		if !BrowserCapablePlatform(platform) {
			return nil, errors.New("the local browser is available on WhatsApp and Telegram channels only")
		}
		if len(out.AllowFrom) == 0 {
			return nil, errors.New("browser_config.allow_from needs at least one sender")
		}
		if ownerUserID == "" || types.IsSyntheticUserID(ownerUserID) {
			return nil, errors.New("the local browser can only be enabled by a signed-in member")
		}
		out.OwnerUserID = ownerUserID
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return types.JSON(b), nil
}

// browserOwnerFor returns the member whose browser msg's sender may use on
// channel, or "" when the channel has not opted in or the sender is not listed.
func browserOwnerFor(channel *IMChannel, msg *IncomingMessage) string {
	if channel == nil || msg == nil || !BrowserCapablePlatform(channel.Platform) {
		return ""
	}
	cfg := ParseChannelBrowserConfig(channel.BrowserConfig)
	if !cfg.Enabled || cfg.OwnerUserID == "" || types.IsSyntheticUserID(cfg.OwnerUserID) {
		return ""
	}
	sender := NormalizeBrowserSender(channel.Platform, msg.UserID)
	if sender == "" {
		return ""
	}
	for _, id := range cfg.AllowFrom {
		if id == sender {
			return cfg.OwnerUserID
		}
	}
	return ""
}

// withChannelBrowser marks ctx so this turn gets the local browser of the
// channel's browser owner, when the sender is allowed to use it.
func withChannelBrowser(ctx context.Context, channel *IMChannel, msg *IncomingMessage) context.Context {
	owner := browserOwnerFor(channel, msg)
	if owner == "" {
		return ctx
	}
	logger.Infof(ctx, "[IM] Local browser enabled for this turn: channel=%s platform=%s", channel.ID, channel.Platform)
	return types.WithBrowserOwner(ctx, owner)
}

// imBrowserEnabled reports whether withChannelBrowser granted this turn a browser.
func imBrowserEnabled(ctx context.Context) bool {
	_, ok := types.BrowserOwnerFromContext(ctx)
	return ok
}
