package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestBuildChannelBrowserConfigNormalizesAndBindsOwner(t *testing.T) {
	raw := types.JSON(`{"enabled":true,"allow_from":["+60 12-345 6789","60123456789"," "],"owner_user_id":"forged"}`)
	got, err := BuildChannelBrowserConfig("whatsapp", raw, "user-1")
	if err != nil {
		t.Fatal(err)
	}
	cfg := ParseChannelBrowserConfig(got)
	if !cfg.Enabled || cfg.OwnerUserID != "user-1" {
		t.Fatalf("owner must come from the saving member, got %+v", cfg)
	}
	if len(cfg.AllowFrom) != 1 || cfg.AllowFrom[0] != "60123456789" {
		t.Fatalf("allowlist not normalized and deduplicated: %v", cfg.AllowFrom)
	}
}

func TestBuildChannelBrowserConfigRejects(t *testing.T) {
	cases := map[string]struct {
		platform, raw, owner string
	}{
		"unsupported platform": {"slack", `{"enabled":true,"allow_from":["U1"]}`, "user-1"},
		"empty allowlist":      {"telegram", `{"enabled":true,"allow_from":[]}`, "user-1"},
		"wildcard":             {"telegram", `{"enabled":true,"allow_from":["*"]}`, "user-1"},
		"api key caller":       {"telegram", `{"enabled":true,"allow_from":["42"]}`, "system-10000"},
		"no caller":            {"telegram", `{"enabled":true,"allow_from":["42"]}`, ""},
		"bad json":             {"telegram", `{"enabled":`, "user-1"},
	}
	for name, tc := range cases {
		if _, err := BuildChannelBrowserConfig(tc.platform, types.JSON(tc.raw), tc.owner); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestBuildChannelBrowserConfigDisabledDropsOwner(t *testing.T) {
	got, err := BuildChannelBrowserConfig("slack", types.JSON(`{"enabled":false,"allow_from":["U1"],"owner_user_id":"x"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := ParseChannelBrowserConfig(got)
	if cfg.Enabled || cfg.OwnerUserID != "" || len(cfg.AllowFrom) != 1 {
		t.Fatalf("disabled config should keep the allowlist only, got %+v", cfg)
	}
}

func browserChannel(platform, cfg string) *IMChannel {
	return &IMChannel{ID: "ch", Platform: platform, BrowserConfig: types.JSON(cfg)}
}

func TestBrowserOwnerForOnlyAllowlistedSenders(t *testing.T) {
	enabled := `{"enabled":true,"allow_from":["60123456789","42"],"owner_user_id":"user-1"}`
	cases := []struct {
		name, platform, cfg, sender, want string
	}{
		{"whatsapp listed", "whatsapp", enabled, "60123456789", "user-1"},
		{"whatsapp formatted", "whatsapp", enabled, "+60 12-345 6789", "user-1"},
		{"telegram listed", "telegram", enabled, "42", "user-1"},
		{"not listed", "telegram", enabled, "43", ""},
		{"empty sender", "telegram", enabled, "", ""},
		{"disabled", "telegram", `{"enabled":false,"allow_from":["42"],"owner_user_id":"user-1"}`, "42", ""},
		{"no owner", "telegram", `{"enabled":true,"allow_from":["42"]}`, "42", ""},
		{"synthetic owner", "telegram", `{"enabled":true,"allow_from":["42"],"owner_user_id":"system-1"}`, "42", ""},
		{"other platform", "slack", enabled, "42", ""},
		{"unset", "telegram", ``, "42", ""},
		{"corrupt", "telegram", `{`, "42", ""},
	}
	for _, tc := range cases {
		got := browserOwnerFor(browserChannel(tc.platform, tc.cfg), &IncomingMessage{UserID: tc.sender})
		if got != tc.want {
			t.Errorf("%s: owner = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestWithChannelBrowserRedirectsBrowserScope(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "system-7")
	ch := browserChannel("telegram", `{"enabled":true,"allow_from":["42"],"owner_user_id":"user-1"}`)

	if got := withChannelBrowser(ctx, ch, &IncomingMessage{UserID: "99"}); imBrowserEnabled(got) {
		t.Fatal("an unlisted sender must not get the browser")
	} else if scope := tools.BrowserSkillScope(got); scope.User != "system-7" {
		t.Fatalf("unlisted sender scope changed: %+v", scope)
	}

	got := withChannelBrowser(ctx, ch, &IncomingMessage{UserID: "42"})
	if !imBrowserEnabled(got) {
		t.Fatal("an allowlisted sender should get the browser")
	}
	if scope := tools.BrowserSkillScope(got); scope.Tenant != 7 || scope.User != "user-1" {
		t.Fatalf("scope = %+v, want tenant 7 user-1", scope)
	}
}

func TestMergeTelegramCredentialsKeepsBlankSecrets(t *testing.T) {
	old := types.JSON(`{"bot_token":"tok","secret_token":"sec","allow_from":"1"}`)
	got, _ := ParseCredentials(MergeUpdatedCredentials("telegram", Credentials(old), Credentials(`{"bot_token":"","allow_from":"42"}`)))
	if got["bot_token"] != "tok" || got["secret_token"] != "sec" || got["allow_from"] != "42" {
		t.Fatalf("merged = %v", got)
	}
	got, _ = ParseCredentials(MergeUpdatedCredentials("telegram", Credentials(old), Credentials(`{"bot_token":"new"}`)))
	if got["bot_token"] != "new" {
		t.Fatalf("a new token must replace the old one, got %v", got)
	}
}

func TestSummaryExposesOnlyTelegramAllowlist(t *testing.T) {
	s := SummarizeIMChannel(IMChannel{Platform: "telegram", Credentials: Credentials(`{"bot_token":"tok","allow_from":"42"}`)})
	got, _ := ParseCredentials(s.Credentials)
	if got["allow_from"] != "42" || got["bot_token"] != nil {
		t.Fatalf("summary credentials = %s", s.Credentials)
	}
	if s := SummarizeIMChannel(IMChannel{Platform: "telegram", Credentials: Credentials(`{"bot_token":"tok"}`)}); s.Credentials != nil {
		t.Fatalf("no allowlist should expose nothing, got %s", s.Credentials)
	}
	// The group allowlist comes back too, alone or with allow_from, or the
	// edit form would clear it on save.
	creds := types.JSON(`{"bot_token":"tok","secret_token":"sec","allow_groups":"-100"}`)
	s = SummarizeIMChannel(IMChannel{Platform: "telegram", Credentials: Credentials(creds)})
	got, _ = ParseCredentials(s.Credentials)
	if got["allow_groups"] != "-100" || got["bot_token"] != nil || got["secret_token"] != nil || len(got) != 1 {
		t.Fatalf("summary credentials = %s", s.Credentials)
	}
}
