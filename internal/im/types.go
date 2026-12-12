package im

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// IMChannel represents an IM channel configuration stored in the database.
// Each channel binds to an agent and contains platform-specific credentials.
type IMChannel struct {
	ID              string      `json:"id"          gorm:"type:varchar(36);primaryKey;default:uuid_generate_v4()"`
	TenantID        uint64      `json:"tenant_id"   gorm:"not null;index:idx_im_channels_tenant"`
	AgentID         string      `json:"agent_id"    gorm:"type:varchar(36);not null;index:idx_im_channels_agent"`
	Platform        string      `json:"platform"    gorm:"type:varchar(20);not null"`
	Name            string      `json:"name"        gorm:"type:varchar(255);not null;default:''"`
	Enabled         bool        `json:"enabled"     gorm:"not null;default:true"`
	Mode            string      `json:"mode"        gorm:"type:varchar(20);not null;default:'websocket'"`
	OutputMode      string      `json:"output_mode"       gorm:"type:varchar(20);not null;default:'stream'"`
	Locale          string      `json:"locale"            gorm:"type:varchar(16);not null;default:''"`
	KnowledgeBaseID string      `json:"knowledge_base_id" gorm:"type:varchar(36);default:''"`
	BotIdentity     string      `json:"bot_identity"      gorm:"type:varchar(255);not null;default:'';uniqueIndex:idx_im_channels_bot_identity,where:deleted_at IS NULL AND bot_identity != ''"`
	SessionMode     string      `json:"session_mode"      gorm:"type:varchar(20);not null;default:'user'"`
	Credentials     Credentials `json:"-"                 gorm:"type:jsonb;not null;default:'{}'"`
	// HandoffConfig holds the automatic human-handoff trigger settings
	// (keywords, fallback threshold, auto-reply, notification webhook).
	// See HandoffConfig / ParseHandoffConfig in handoff.go for the shape.
	HandoffConfig types.JSON `json:"handoff_config" gorm:"type:jsonb;not null;default:'{}'"`
	// BrowserConfig lets allowlisted senders drive a member's paired local
	// browser. See ChannelBrowserConfig in browser.go for the shape.
	BrowserConfig types.JSON     `json:"browser_config" gorm:"type:jsonb;not null;default:'{}'"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at"  gorm:"index"`
}

func (IMChannel) TableName() string {
	return "im_channels"
}

// IMChannelSummary is the HTTP-safe response shape for IM channels.
// Credentials are not returned by list or mutation endpoints; callers observe
// presence via CredentialsConfigured. WhatsApp is the one exception: its
// credentials (device_jid, allow_from, allow_groups) carry no secret — the
// session keys live in whatsmeow's own tables — and the edit form needs them
// back to show the bound state and allowlists without forcing a re-pair.
// Telegram returns only its allowlists (see PublicCredentials).
type IMChannelSummary struct {
	ID                    string     `json:"id"`
	TenantID              uint64     `json:"tenant_id"`
	AgentID               string     `json:"agent_id"`
	Platform              string     `json:"platform"`
	Name                  string     `json:"name"`
	Enabled               bool       `json:"enabled"`
	Mode                  string     `json:"mode"`
	OutputMode            string     `json:"output_mode"`
	Locale                string     `json:"locale"`
	KnowledgeBaseID       string     `json:"knowledge_base_id"`
	BotIdentity           string     `json:"bot_identity"`
	SessionMode           string     `json:"session_mode"`
	CredentialsConfigured bool       `json:"credentials_configured"`
	Credentials           types.JSON `json:"credentials,omitempty"`
	// HandoffConfig is safe to expose on all platforms: it holds operator
	// trigger settings, not platform secrets, and the edit form needs it back.
	HandoffConfig types.JSON `json:"handoff_config,omitempty"`
	// BrowserConfig holds the sender allowlist and the member whose browser
	// is used; neither is a secret, and the edit form needs them back.
	BrowserConfig types.JSON `json:"browser_config,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// SummarizeIMChannel converts a stored channel into its list response shape.
func SummarizeIMChannel(ch IMChannel) IMChannelSummary {
	summary := IMChannelSummary{
		ID:                    ch.ID,
		TenantID:              ch.TenantID,
		AgentID:               ch.AgentID,
		Platform:              ch.Platform,
		Name:                  ch.Name,
		Enabled:               ch.Enabled,
		Mode:                  ch.Mode,
		OutputMode:            ch.OutputMode,
		Locale:                ch.Locale,
		KnowledgeBaseID:       ch.KnowledgeBaseID,
		BotIdentity:           sanitizeBotIdentityForResponse(ch.BotIdentity),
		SessionMode:           ch.SessionMode,
		CredentialsConfigured: imCredentialsConfigured(ch.Credentials),
		HandoffConfig:         ch.HandoffConfig,
		BrowserConfig:         ch.BrowserConfig,
		CreatedAt:             ch.CreatedAt,
		UpdatedAt:             ch.UpdatedAt,
	}
	if ch.Platform == string(PlatformWhatsApp) {
		summary.Credentials = types.JSON(ch.Credentials)
	} else if pub := PublicCredentials(ch.Platform, ch.Credentials); pub != nil {
		// Telegram's sender allowlist is not a secret; the token stays redacted.
		summary.Credentials = pub
	}
	return summary
}

// SummarizeIMChannels converts stored channels into list response shapes.
func SummarizeIMChannels(channels []IMChannel) []IMChannelSummary {
	out := make([]IMChannelSummary, 0, len(channels))
	for _, ch := range channels {
		out = append(out, SummarizeIMChannel(ch))
	}
	return out
}

func imCredentialsConfigured(cred Credentials) bool {
	if IsEmptyOrNullCredentials(cred) {
		return false
	}
	var raw map[string]any
	if err := json.Unmarshal(cred, &raw); err != nil {
		return false
	}
	return hasConfiguredCredentialValue(raw)
}

func hasConfiguredCredentialValue(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) != ""
	case map[string]any:
		for _, child := range val {
			if hasConfiguredCredentialValue(child) {
				return true
			}
		}
	case []any:
		for _, elem := range val {
			if hasConfiguredCredentialValue(elem) {
				return true
			}
		}
	}
	return false
}

func (ch *IMChannel) BeforeCreate(tx *gorm.DB) error {
	if ch.ID == "" {
		ch.ID = uuid.New().String()
	}
	if ch.Mode == "" {
		if ch.Platform == "mattermost" || ch.Platform == "yunzhijia" {
			ch.Mode = "webhook"
		} else {
			ch.Mode = "websocket"
		}
	}
	if ch.OutputMode == "" {
		ch.OutputMode = "stream"
	}
	if ch.SessionMode == "" {
		ch.SessionMode = string(SessionModeUser)
	}
	if err := ch.validateSessionMode(); err != nil {
		return err
	}
	if err := ch.normalizeAndValidateLocale(); err != nil {
		return err
	}
	ch.BotIdentity = ch.computeBotIdentity()
	return nil
}

// BeforeSave ensures bot_identity is recomputed and session_mode is validated
// on every save (create + update).
func (ch *IMChannel) BeforeSave(tx *gorm.DB) error {
	if ch.SessionMode == "" {
		ch.SessionMode = string(SessionModeUser)
	}
	// Save() writes every field, so an unset JSON column must fall back to '{}'
	// or it would violate NOT NULL.
	if len(ch.HandoffConfig) == 0 {
		ch.HandoffConfig = types.JSON("{}")
	}
	if len(ch.BrowserConfig) == 0 {
		ch.BrowserConfig = types.JSON("{}")
	}
	if err := ch.validateSessionMode(); err != nil {
		return err
	}
	if err := ch.normalizeAndValidateLocale(); err != nil {
		return err
	}
	ch.BotIdentity = ch.computeBotIdentity()
	return nil
}

func (ch *IMChannel) normalizeAndValidateLocale() error {
	locale := strings.TrimSpace(ch.Locale)
	if locale == "" {
		ch.Locale = ""
		return nil
	}
	if normalized := types.NormalizeSupportedLocale(locale); normalized != "" {
		ch.Locale = normalized
		return nil
	}
	return fmt.Errorf("invalid locale: %s", locale)
}

// validateSessionMode checks that SessionMode holds a supported value.
func (ch *IMChannel) validateSessionMode() error {
	switch SessionMode(ch.SessionMode) {
	case SessionModeUser, SessionModeThread:
		return nil
	default:
		return fmt.Errorf("invalid session_mode: %s", ch.SessionMode)
	}
}

// computeBotIdentity derives a unique bot identity string from the channel's
// platform, mode, and credentials. Returns "" if no identity can be extracted.
func (ch *IMChannel) computeBotIdentity() string {
	creds := make(map[string]interface{})
	if err := json.Unmarshal([]byte(ch.Credentials), &creds); err != nil {
		return ""
	}

	str := func(key string) string {
		if v, ok := creds[key]; ok {
			switch val := v.(type) {
			case string:
				return val
			case float64:
				return fmt.Sprintf("%.0f", val)
			}
		}
		return ""
	}

	switch ch.Platform {
	case "wecom":
		switch ch.Mode {
		case "websocket":
			if botID := str("bot_id"); botID != "" {
				return "wecom:ws:" + botID
			}
		case "webhook":
			corpID := str("corp_id")
			agentID := str("corp_agent_id")
			if corpID != "" && agentID != "" {
				return "wecom:wh:" + corpID + ":" + agentID
			}
		}
	// Feishu and Lark app_ids live in separate clouds and never collide, so the
	// platform prefix keeps the same app_id on both from looking like one bot.
	case "feishu", "lark":
		if appID := str("app_id"); appID != "" {
			return ch.Platform + ":" + appID
		}
	case "telegram":
		if botToken := str("bot_token"); botToken != "" {
			// Use only the public numeric bot ID (before the colon) as identity;
			// never store a raw token when the delimiter is absent.
			if idx := strings.Index(botToken, ":"); idx > 0 {
				return "telegram:" + botToken[:idx]
			}
		}
	case "dingtalk":
		if clientID := str("client_id"); clientID != "" {
			return "dingtalk:" + clientID
		}
	case "mattermost":
		if tok := str("outgoing_token"); tok != "" {
			return hashMattermostBotIdentity(tok)
		}
	case "wechat":
		if botID := str("ilink_bot_id"); botID != "" {
			return "wechat:" + botID
		}
	case "qqbot":
		if appID := str("app_id"); appID != "" {
			return "qqbot:" + appID
		}
	case "whatsapp":
		// device_jid looks like "8613800138000:12@s.whatsapp.net"; the user
		// part (phone number) is stable across re-pairings while the device
		// index changes, so key on the phone number only.
		if deviceJID := str("device_jid"); deviceJID != "" {
			phone := deviceJID
			if idx := strings.IndexAny(phone, ":@"); idx > 0 {
				phone = phone[:idx]
			}
			return "whatsapp:" + phone
		}
	case "yunzhijia":
		if sendMsgURL := str("send_msg_url"); sendMsgURL != "" {
			parsed, err := url.Parse(sendMsgURL)
			if err != nil {
				return ""
			}
			if token := strings.TrimSpace(parsed.Query().Get("yzjtoken")); token != "" {
				return fmt.Sprintf("yunzhijia:%x", sha256.Sum256([]byte(token)))
			}
		}
	}
	return ""
}

const (
	mattermostLegacyBotIdentityPrefix = "mattermost:wh:"
	mattermostHashedBotIdentityPrefix = "mattermost:wh:sha256:"
)

func hashMattermostBotIdentity(tok string) string {
	return fmt.Sprintf("%s%x", mattermostHashedBotIdentityPrefix, sha256.Sum256([]byte(tok)))
}

// candidateBotIdentities returns the canonical bot_identity along with any
// legacy pre-hash representation so duplicate detection still matches rows
// created before Mattermost tokens were hashed.
func (ch *IMChannel) candidateBotIdentities() []string {
	primary := ch.computeBotIdentity()
	if primary == "" {
		return nil
	}
	out := []string{primary}
	if ch.Platform == "mattermost" {
		creds := make(map[string]interface{})
		if err := json.Unmarshal(ch.Credentials, &creds); err == nil {
			if tok, ok := creds["outgoing_token"].(string); ok && tok != "" {
				legacy := mattermostLegacyBotIdentityPrefix + tok
				if legacy != primary {
					out = append(out, legacy)
				}
			}
		}
	}
	return out
}

// sanitizeBotIdentityForResponse ensures legacy unhashed Mattermost or
// malformed Telegram bot_identity rows cannot leak raw tokens in HTTP responses.
func sanitizeBotIdentityForResponse(identity string) string {
	if strings.HasPrefix(identity, mattermostHashedBotIdentityPrefix) {
		return identity
	}
	if strings.HasPrefix(identity, mattermostLegacyBotIdentityPrefix) {
		suffix := strings.TrimPrefix(identity, mattermostLegacyBotIdentityPrefix)
		return hashMattermostBotIdentity(suffix)
	}
	const telegramPrefix = "telegram:"
	if strings.HasPrefix(identity, telegramPrefix) {
		suffix := strings.TrimPrefix(identity, telegramPrefix)
		if suffix == "" || isASCIIDigits(suffix) {
			return identity
		}
		return ""
	}
	return identity
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// ChannelSession maps an IM channel (user+chat combination) to a WeKnora session.
// This allows the IM integration to maintain conversation continuity.
type ChannelSession struct {
	ID          string `json:"id"            gorm:"type:varchar(36);primaryKey;default:uuid_generate_v4()"`
	Platform    string `json:"platform"      gorm:"type:varchar(20);not null"`
	UserID      string `json:"user_id"       gorm:"type:varchar(128);not null"`
	ChatID      string `json:"chat_id"       gorm:"type:varchar(128);not null;default:''"`
	ThreadID    string `json:"thread_id"     gorm:"type:varchar(128);not null;default:''"`
	SessionID   string `json:"session_id"    gorm:"type:varchar(36);not null;index"`
	TenantID    uint64 `json:"tenant_id"     gorm:"not null;index"`
	AgentID     string `json:"agent_id"      gorm:"type:varchar(36);default:''"`
	IMChannelID string `json:"im_channel_id" gorm:"type:varchar(36);default:''"`
	Status      string `json:"status"        gorm:"type:varchar(20);not null;default:'active'"`
	// HandlingMode is who answers this conversation: HandlingModeBot (default,
	// the QA pipeline replies) or HandlingModeHuman (an operator took over —
	// inbound messages are recorded but the bot stays silent).
	HandlingMode string `json:"handling_mode" gorm:"type:varchar(20);not null;default:'bot'"`
	// HandlingExpiresAt, when set in human mode, is the moment the conversation
	// automatically falls back to the bot. Nil in human mode means the takeover
	// lasts until an operator releases it. Always nil in bot mode.
	HandlingExpiresAt *time.Time `json:"handling_expires_at"`
	// HandlingTimeoutMinutes is the takeover window length chosen by the
	// operator; each manual reply refreshes HandlingExpiresAt to now+timeout so
	// the bot never barges into an ongoing human conversation. 0 = no expiry.
	HandlingTimeoutMinutes int `json:"handling_timeout_minutes" gorm:"not null;default:0"`
	// ConsecutiveFailures counts the bot's unanswered messages in a row (reset
	// on every answered one); the handoff fallback trigger fires off it.
	ConsecutiveFailures int `json:"consecutive_failures" gorm:"not null;default:0"`
	// HandoffNotifiedAt is when this conversation last fired a handoff
	// notification; repeated triggers within the cooldown stay silent.
	HandoffNotifiedAt *time.Time `json:"handoff_notified_at"`
	// PeerName is the conversation peer's IM display name (WhatsApp push name
	// etc.), captured from inbound messages so the operator inbox can show a
	// human label instead of a bare phone number / platform ID.
	PeerName string `json:"peer_name" gorm:"type:varchar(255);not null;default:''"`
	// OperatorUnreadCount counts user messages recorded since an operator last
	// opened this conversation in the inbox; MarkInboxRead resets it.
	OperatorUnreadCount int `json:"operator_unread_count" gorm:"not null;default:0"`
	// LastMessagePreview/Role/At denormalize the most recent recorded message
	// (either side) so the inbox list never has to touch the messages table.
	LastMessagePreview string         `json:"last_message_preview" gorm:"type:varchar(500);not null;default:''"`
	LastMessageRole    string         `json:"last_message_role"    gorm:"type:varchar(20);not null;default:''"`
	LastMessageAt      *time.Time     `json:"last_message_at"`
	Metadata           types.JSON     `json:"metadata"      gorm:"type:jsonb;default:'{}'"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at"    gorm:"index"`
}

func (ChannelSession) TableName() string {
	return "im_channel_sessions"
}

func (cs *ChannelSession) BeforeCreate(tx *gorm.DB) error {
	if cs.ID == "" {
		cs.ID = uuid.New().String()
	}
	if cs.Status == "" {
		cs.Status = "active"
	}
	if cs.HandlingMode == "" {
		cs.HandlingMode = HandlingModeBot
	}
	return nil
}
