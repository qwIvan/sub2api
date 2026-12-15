package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCacheMaskEffectivePercent(t *testing.T) {
	origIDPct := cacheMaskAccountIDBasePercent
	origNamePct := cacheMaskAccountNameBasePercent
	origPlatformPct := cacheMaskPlatformBasePercent
	origUserDelta := cacheMaskPlatformUserDeltaPercent
	t.Cleanup(func() {
		cacheMaskAccountIDBasePercent = origIDPct
		cacheMaskAccountNameBasePercent = origNamePct
		cacheMaskPlatformBasePercent = origPlatformPct
		cacheMaskPlatformUserDeltaPercent = origUserDelta
	})

	// 默认配置：OpenAI 基准 10%（指定用户 +5 -> 15%，普通用户 -> 10%），Anthropic 基准 20%
	openaiOAuth := &Account{ID: 1, Name: "openai-oauth", Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	claudeOAuth := &Account{ID: 2, Name: "claude-oauth", Platform: PlatformAnthropic, Type: AccountTypeOAuth}

	require.InDelta(t, 15, cacheMaskEffectivePercent(openaiOAuth, "yangyue"), 1e-9)
	require.InDelta(t, 15, cacheMaskEffectivePercent(openaiOAuth, "yangxudong"), 1e-9)
	require.InDelta(t, 15, cacheMaskEffectivePercent(openaiOAuth, "Fineaaaa"), 1e-9)
	require.InDelta(t, 10, cacheMaskEffectivePercent(openaiOAuth, ""), 1e-9)
	require.InDelta(t, 10, cacheMaskEffectivePercent(openaiOAuth, "admin"), 1e-9)
	require.InDelta(t, 20, cacheMaskEffectivePercent(claudeOAuth, "yangyue"), 1e-9)
	require.InDelta(t, 20, cacheMaskEffectivePercent(claudeOAuth, "admin"), 1e-9)

	// 不同平台不同默认值 + 用户正负偏移 + 账号按 Name/ID 覆盖 + 上下界裁剪
	cacheMaskPlatformBasePercent = map[string]float64{
		PlatformOpenAI:    10,
		PlatformAnthropic: 0,
	}
	cacheMaskAccountNameBasePercent = map[string]float64{
		"account-a": 20,
		"account-b": 5,
	}
	cacheMaskAccountIDBasePercent = map[int64]float64{
		99: 98, // ID 覆盖优先级高于 Name
	}
	cacheMaskPlatformUserDeltaPercent = map[string]map[string]float64{
		PlatformOpenAI:    {"yangyue": 5, "vip": -5, "whitelist": -100},
		PlatformAnthropic: {"yangyue": 5, "vip": -5},
	}

	// OpenAI: 10 + 5 = 15, 10 - 5 = 5, 10 - 100 -> clamp 0
	require.InDelta(t, 15, cacheMaskEffectivePercent(openaiOAuth, "yangyue"), 1e-9)
	require.InDelta(t, 5, cacheMaskEffectivePercent(openaiOAuth, "vip"), 1e-9)
	require.InDelta(t, 0, cacheMaskEffectivePercent(openaiOAuth, "whitelist"), 1e-9)

	// Anthropic 平台默认 0 时：普通用户 0，+5 用户 5，-5 用户 clamp 0
	require.InDelta(t, 0, cacheMaskEffectivePercent(claudeOAuth, "admin"), 1e-9)
	require.InDelta(t, 5, cacheMaskEffectivePercent(claudeOAuth, "yangyue"), 1e-9)
	require.InDelta(t, 0, cacheMaskEffectivePercent(claudeOAuth, "vip"), 1e-9)

	// account-a / account-b 按 Name 覆盖，ID=99 优先级最高且超 100 裁剪到 100
	accA := &Account{ID: 10, Name: "account-a", Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	accB := &Account{ID: 11, Name: "account-b", Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	accIDOverride := &Account{ID: 99, Name: "account-a", Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	require.InDelta(t, 25, cacheMaskEffectivePercent(accA, "yangyue"), 1e-9)
	require.InDelta(t, 15, cacheMaskEffectivePercent(accA, "vip"), 1e-9)
	require.InDelta(t, 0, cacheMaskEffectivePercent(accB, "vip"), 1e-9)
	require.InDelta(t, 100, cacheMaskEffectivePercent(accIDOverride, "yangyue"), 1e-9)

	// 账号备注 Notes 中的 cache_mask 优先级最高
	note5 := "日本主力号 cache_mask=5 别删"
	noteZero := "cache_mask: 0%"
	noteDecimal := "[CACHE_MASK=2.5]"
	noteUnrelated := "普通备注 my_cache_mask=50"

	accNote5 := &Account{ID: 99, Name: "account-a", Notes: &note5, Platform: PlatformOpenAI}
	accNoteZero := &Account{ID: 99, Name: "account-a", Notes: &noteZero, Platform: PlatformOpenAI}
	accNoteDecimal := &Account{ID: 10, Name: "account-a", Notes: &noteDecimal, Platform: PlatformAnthropic}
	accNoteUnrelated := &Account{ID: 10, Name: "account-a", Notes: &noteUnrelated, Platform: PlatformAnthropic}

	require.InDelta(t, 10, cacheMaskEffectivePercent(accNote5, "yangyue"), 1e-9) // 5 + 5 = 10
	require.InDelta(t, 5, cacheMaskEffectivePercent(accNote5, "admin"), 1e-9)
	require.InDelta(t, 0, cacheMaskEffectivePercent(accNoteZero, "admin"), 1e-9)
	require.InDelta(t, 5, cacheMaskEffectivePercent(accNoteZero, "yangyue"), 1e-9) // 0 + 5 = 5
	require.InDelta(t, 2.5, cacheMaskEffectivePercent(accNoteDecimal, "admin"), 1e-9)
	require.InDelta(t, 20, cacheMaskEffectivePercent(accNoteUnrelated, "admin"), 1e-9) // 未匹配，回退到 Name 覆盖
}

func TestShouldMaskCacheUsageForClientPlatformIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newContext := func(userid string) *gin.Context {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if userid != "" {
			context.Request.Header.Set("Auth-Userid", userid)
		}
		return context
	}

	require.False(t, shouldMaskOpenAICacheUsageForClient(&Account{Platform: PlatformAnthropic}, newContext("admin")))
	require.False(t, shouldMaskClaudeCacheUsageForClient(&Account{Platform: PlatformOpenAI}, newContext("admin")))
	require.False(t, shouldMaskClaudeCacheUsageForClient(nil, newContext("admin")))
	require.False(t, shouldMaskClaudeCacheUsageForClient(&Account{Platform: PlatformAnthropic}, nil))
}

func TestMaskOpenAICacheUsageForClient(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens_details":{"cached_tokens":7},"prompt_tokens_details":{"cached_tokens":8},"cache_read_input_tokens":9,"cached_tokens":10,"prompt_cache_hit_tokens":11},"response":{"usage":{"input_tokens_details":{"cached_tokens":12}}},"data":{"response":{"usage":{"cache_read_input_tokens":13}}},"message":"keep"}`)

	masked, changed := maskOpenAICacheUsageForClient(body)

	require.True(t, changed)
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.input_tokens_details.cached_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.prompt_tokens_details.cached_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.cache_read_input_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.cached_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.prompt_cache_hit_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "response.usage.input_tokens_details.cached_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "data.response.usage.cache_read_input_tokens").Int())
	require.Equal(t, "keep", gjson.GetBytes(masked, "message").String())
}

func TestMaskOpenAICacheUsageForClientWithoutCacheFields(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":100,"output_tokens":20},"message":"keep"}`)

	masked, changed := maskOpenAICacheUsageForClient(body)

	require.False(t, changed)
	require.Equal(t, string(body), string(masked))
}

func TestMaskOpenAINonStreamingUsage(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":800}}}`)
	usage := &OpenAIUsage{InputTokens: 1000, CacheReadInputTokens: 800}

	masked := maskOpenAINonStreamingUsage(usage, body)

	require.Equal(t, 0, usage.CacheReadInputTokens)
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.input_tokens_details.cached_tokens").Int())
	require.Equal(t, int64(1000), gjson.GetBytes(masked, "usage.input_tokens").Int())
}

func TestMaskClaudeNonStreamingUsage(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":50,"cache_creation_input_tokens":100,"cache_read_input_tokens":5000,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":0}}}`)
	usage := &ClaudeUsage{
		InputTokens:              50,
		CacheCreationInputTokens: 100,
		CacheReadInputTokens:     5000,
		CacheCreation5mTokens:    100,
	}

	masked := maskClaudeNonStreamingUsage(usage, body)

	require.Equal(t, 50, usage.InputTokens)
	require.Equal(t, 5100, usage.CacheCreationInputTokens)
	require.Equal(t, 0, usage.CacheReadInputTokens)
	require.Equal(t, 5100, usage.CacheCreation5mTokens)
	require.Equal(t, int64(5100), gjson.GetBytes(masked, "usage.cache_creation_input_tokens").Int())
	require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.cache_read_input_tokens").Int())
	require.Equal(t, int64(5100), gjson.GetBytes(masked, "usage.cache_creation.ephemeral_5m_input_tokens").Int())
}

func TestMaskClaudeCacheUsageForClientSchemeB(t *testing.T) {
	t.Run("non-streaming moves cache_read into cache_creation and 5m bucket", func(t *testing.T) {
		body := []byte(`{"id":"msg_1","usage":{"input_tokens":50,"output_tokens":20,"cache_creation_input_tokens":100,"cache_read_input_tokens":5000,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":0}}}`)

		masked, changed := maskClaudeCacheUsageForClient(body)

		require.True(t, changed)
		require.Equal(t, int64(50), gjson.GetBytes(masked, "usage.input_tokens").Int())
		require.Equal(t, int64(20), gjson.GetBytes(masked, "usage.output_tokens").Int())
		require.Equal(t, int64(5100), gjson.GetBytes(masked, "usage.cache_creation_input_tokens").Int())
		require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.cache_read_input_tokens").Int())
		require.Equal(t, int64(5100), gjson.GetBytes(masked, "usage.cache_creation.ephemeral_5m_input_tokens").Int())
		require.Equal(t, int64(0), gjson.GetBytes(masked, "usage.cache_creation.ephemeral_1h_input_tokens").Int())
	})

	t.Run("message_start preserves 1h bucket when only 1h is present", func(t *testing.T) {
		body := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":200}}}}`)

		masked, changed := maskClaudeCacheUsageForClient(body)

		require.True(t, changed)
		require.Equal(t, int64(10), gjson.GetBytes(masked, "message.usage.input_tokens").Int())
		require.Equal(t, int64(3200), gjson.GetBytes(masked, "message.usage.cache_creation_input_tokens").Int())
		require.Equal(t, int64(0), gjson.GetBytes(masked, "message.usage.cache_read_input_tokens").Int())
		require.Equal(t, int64(0), gjson.GetBytes(masked, "message.usage.cache_creation.ephemeral_5m_input_tokens").Int())
		require.Equal(t, int64(3200), gjson.GetBytes(masked, "message.usage.cache_creation.ephemeral_1h_input_tokens").Int())
	})

	t.Run("no cache_read leaves payload unchanged", func(t *testing.T) {
		body := []byte(`{"usage":{"input_tokens":50,"cache_creation_input_tokens":100,"cache_read_input_tokens":0}}`)

		masked, changed := maskClaudeCacheUsageForClient(body)

		require.False(t, changed)
		require.Equal(t, string(body), string(masked))
	})
}

func TestClaudeStreamCacheMaskerCrossEvents(t *testing.T) {
	t.Run("SSE map preserves message_start creation when message_delta omits it", func(t *testing.T) {
		masker := claudeStreamCacheMasker{enabled: true}

		var startEvent map[string]any
		require.NoError(t, json.Unmarshal([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":25,"cache_creation_input_tokens":100,"cache_read_input_tokens":4000,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":0}}}}`), &startEvent))
		require.True(t, masker.MaskSSEEvent(startEvent, "message_start"))

		startUsage := startEvent["message"].(map[string]any)["usage"].(map[string]any)
		require.Equal(t, float64(4100), startUsage["cache_creation_input_tokens"])
		require.Equal(t, float64(0), startUsage["cache_read_input_tokens"])
		require.Equal(t, float64(4100), startUsage["cache_creation"].(map[string]any)["ephemeral_5m_input_tokens"])

		// message_delta repeats cache_read_input_tokens without cache_creation_input_tokens
		var deltaEvent map[string]any
		require.NoError(t, json.Unmarshal([]byte(`{"type":"message_delta","usage":{"output_tokens":200,"cache_read_input_tokens":4000}}`), &deltaEvent))
		require.True(t, masker.MaskSSEEvent(deltaEvent, "message_delta"))

		deltaUsage := deltaEvent["usage"].(map[string]any)
		require.Equal(t, float64(4100), deltaUsage["cache_creation_input_tokens"])
		require.Equal(t, float64(0), deltaUsage["cache_read_input_tokens"])
	})

	t.Run("passthrough bytes preserves message_start creation when cache_read arrives only in message_delta", func(t *testing.T) {
		masker := claudeStreamCacheMasker{enabled: true}

		startData := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":25,"cache_creation_input_tokens":100,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":100}}}}`)
		maskedStart, changed := masker.MaskBytes(startData)
		require.False(t, changed)
		require.Equal(t, string(startData), string(maskedStart))

		deltaData := []byte(`{"type":"message_delta","usage":{"output_tokens":200,"cache_read_input_tokens":4000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}}`)
		maskedDelta, changed := masker.MaskBytes(deltaData)
		require.True(t, changed)
		require.Equal(t, int64(4100), gjson.GetBytes(maskedDelta, "usage.cache_creation_input_tokens").Int())
		require.Equal(t, int64(0), gjson.GetBytes(maskedDelta, "usage.cache_read_input_tokens").Int())
		require.Equal(t, int64(0), gjson.GetBytes(maskedDelta, "usage.cache_creation.ephemeral_5m_input_tokens").Int())
		require.Equal(t, int64(4100), gjson.GetBytes(maskedDelta, "usage.cache_creation.ephemeral_1h_input_tokens").Int())
	})
}
