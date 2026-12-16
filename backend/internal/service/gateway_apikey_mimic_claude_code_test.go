package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAccount_MimicClaudeCodeNotes(t *testing.T) {
	tests := []struct {
		name              string
		account           *Account
		wantNotesEnabled  bool
		wantShouldMimicCC bool
	}{
		{
			name:              "nil account",
			account:           nil,
			wantNotesEnabled:  false,
			wantShouldMimicCC: false,
		},
		{
			name:              "apikey exact mimic_claude_code=1",
			account:           &Account{Type: AccountTypeAPIKey, Notes: strPtr("mimic_claude_code=1")},
			wantNotesEnabled:  true,
			wantShouldMimicCC: true,
		},
		{
			name:              "apikey mixed with chinese notes and cache_mask",
			account:           &Account{Type: AccountTypeAPIKey, Notes: strPtr("中转站A; cache_mask=10, mimic_claude_code=1 备用")},
			wantNotesEnabled:  true,
			wantShouldMimicCC: true,
		},
		{
			name:              "apikey uppercase and colon separator",
			account:           &Account{Type: AccountTypeAPIKey, Notes: strPtr("(MIMIC_CLAUDE_CODE: true)")},
			wantNotesEnabled:  true,
			wantShouldMimicCC: true,
		},
		{
			name:              "apikey disabled mimic_claude_code=0",
			account:           &Account{Type: AccountTypeAPIKey, Notes: strPtr("mimic_claude_code=0")},
			wantNotesEnabled:  false,
			wantShouldMimicCC: false,
		},
		{
			name:              "apikey partial number mimic_claude_code=10 does not match",
			account:           &Account{Type: AccountTypeAPIKey, Notes: strPtr("mimic_claude_code=10")},
			wantNotesEnabled:  false,
			wantShouldMimicCC: false,
		},
		{
			name:              "apikey prefixed key does not match",
			account:           &Account{Type: AccountTypeAPIKey, Notes: strPtr("no_mimic_claude_code=1")},
			wantNotesEnabled:  false,
			wantShouldMimicCC: false,
		},
		{
			name:              "apikey nil notes",
			account:           &Account{Type: AccountTypeAPIKey},
			wantNotesEnabled:  false,
			wantShouldMimicCC: false,
		},
		{
			name:              "oauth always mimics regardless of notes",
			account:           &Account{Type: AccountTypeOAuth, Notes: strPtr("mimic_claude_code=1")},
			wantNotesEnabled:  false,
			wantShouldMimicCC: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.wantNotesEnabled, tt.account.IsMimicClaudeCodeNotesEnabled())
			require.Equal(t, tt.wantShouldMimicCC, tt.account.ShouldMimicClaudeCode())
		})
	}
}

func TestBuildUpstreamRequest_APIKeyMimicClaudeCode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Request.Header.Set("User-Agent", "opencode/1.0")
	c.Request.Header.Set("X-App", "custom-client")

	account := &Account{
		ID:       301,
		Name:     "relay-apikey-cc",
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Notes:    strPtr("中转 mimic_claude_code=1"),
		Credentials: map[string]any{
			"api_key":  "sk-relay-test-key",
			"base_url": "https://api.anthropic.com",
		},
	}

	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-sonnet-4-5","stream":true,"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.0.0.abc; cc_entrypoint=cli;"},{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}],"messages":[{"role":"user","content":"hello world from api key mimicry test"}]}`)

	req, wireBody, err := svc.buildUpstreamRequest(
		context.Background(),
		c,
		account,
		body,
		"sk-relay-test-key",
		"apikey",
		"claude-sonnet-4-5",
		true,
		true,
	)
	require.NoError(t, err)
	require.NotNil(t, req)

	// Keeps API key auth instead of OAuth Bearer
	require.Equal(t, "sk-relay-test-key", getHeaderRaw(req.Header, "x-api-key"))
	require.Empty(t, getHeaderRaw(req.Header, "authorization"))

	// Forces Claude Code CLI headers
	ua := getHeaderRaw(req.Header, "User-Agent")
	require.True(t, strings.HasPrefix(ua, "claude-cli/"), "unexpected User-Agent: %s", ua)
	require.Equal(t, "cli", getHeaderRaw(req.Header, "x-app"))
	require.Equal(t, "application/json", getHeaderRaw(req.Header, "Accept"))
	require.Equal(t, "stream", getHeaderRaw(req.Header, "x-stainless-helper-method"))
	require.NotEmpty(t, getHeaderRaw(req.Header, "x-client-request-id"))

	// Beta header includes claude-code beta but strips oauth-2025-04-20 for apikey
	beta := getHeaderRaw(req.Header, "anthropic-beta")
	require.Contains(t, beta, claude.BetaClaudeCode)
	require.NotContains(t, beta, claude.BetaOAuth)

	// Billing block cc_version synced to outbound User-Agent version
	expectedVer := ExtractCLIVersion(ua)
	require.NotEmpty(t, expectedVer)
	billingText := gjson.GetBytes(wireBody, "system.0.text").String()
	require.Contains(t, billingText, "cc_version="+expectedVer+".")
}

func TestApplyClaudeCodeOAuthMimicryToBody_APIKeyNotesEnabled(t *testing.T) {
	account := &Account{
		ID:       302,
		Name:     "relay-apikey-body",
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Notes:    strPtr("mimic_claude_code=1"),
	}

	svc := &GatewayService{cfg: &config.Config{}}
	rawBody := []byte(`{"model":"claude-sonnet-4-5","system":"You are a helpful assistant.","messages":[{"role":"user","content":"hi there"}]}`)

	out := svc.applyClaudeCodeOAuthMimicryToBody(context.Background(), nil, account, rawBody, "You are a helpful assistant.", "claude-sonnet-4-5")
	require.True(t, gjson.GetBytes(out, "system").IsArray())
	require.True(t, strings.HasPrefix(gjson.GetBytes(out, "system.0.text").String(), "x-anthropic-billing-header:"))
}

func TestBuildCountTokensRequest_APIKeyMimicClaudeCode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)
	c.Request.Header.Set("User-Agent", "curl/8.0")

	account := &Account{
		ID:       303,
		Name:     "relay-apikey-ct",
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Notes:    strPtr("mimic_claude_code=1"),
		Credentials: map[string]any{
			"api_key":  "sk-relay-ct-key",
			"base_url": "https://api.anthropic.com",
		},
	}

	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"count me"}]}`)

	req, _, err := svc.buildCountTokensRequest(
		context.Background(),
		c,
		account,
		body,
		"sk-relay-ct-key",
		"apikey",
		"claude-sonnet-4-5",
		true,
	)
	require.NoError(t, err)
	require.NotNil(t, req)

	require.Equal(t, "sk-relay-ct-key", getHeaderRaw(req.Header, "x-api-key"))
	require.True(t, strings.HasPrefix(getHeaderRaw(req.Header, "User-Agent"), "claude-cli/"))
	beta := getHeaderRaw(req.Header, "anthropic-beta")
	require.Contains(t, beta, claude.BetaClaudeCode)
	require.Contains(t, beta, claude.BetaTokenCounting)
	require.NotContains(t, beta, claude.BetaOAuth)
}
