package service

import (
	"bytes"
	"math/rand"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 平台默认缓存丢失概率（百分点 0 ~ 100，例如 10 表示 10%）。
// OAuth 等未单独覆盖的账号会自动继承所属平台的默认值。
var cacheMaskPlatformBasePercent = map[string]float64{
	PlatformOpenAI:    10, // 10%
	PlatformAnthropic: 20, // 20%
}

// 账号级基准丢失概率覆盖（百分点 0 ~ 100，优先级高于平台默认值，按 Account.ID 匹配）。
// 例：12: 0（该账号关闭）、34: 20（该账号基准 20%）。
var cacheMaskAccountIDBasePercent = map[int64]float64{}

// 账号级基准丢失概率覆盖（百分点 0 ~ 100，按 Account.Name 匹配，优先级低于 Account.ID、高于平台默认值）。
// 例："account-a": 5, "account-b": 20。
var cacheMaskAccountNameBasePercent = map[string]float64{}

// 分平台的用户概率偏移量（百分点，可正可负，按 Auth-Userid 匹配，未配置默认 0）。
// 最终概率 = clamp(账号基准概率 + 用户偏移量, 0, 100)。
// 例：基准 10，配置 +5 -> 15%；配置 -5 -> 5%；配置 -100 -> 0%（相当于白名单）。
var cacheMaskPlatformUserDeltaPercent = map[string]map[string]float64{
	PlatformOpenAI: {
		"yangyue":    5,
		"yangxudong": 5,
		"Fineaaaa":   5,
	},
}

var cacheMaskNotesPattern = regexp.MustCompile(`(?i)(?:^|[\s,;|\[（(])cache_mask\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*%?`)

func parseCacheMaskPercentFromNotes(notes *string) (float64, bool) {
	if notes == nil {
		return 0, false
	}
	raw := strings.TrimSpace(*notes)
	if raw == "" {
		return 0, false
	}
	matches := cacheMaskNotesPattern.FindStringSubmatch(raw)
	if len(matches) < 2 {
		return 0, false
	}
	pct, err := strconv.ParseFloat(matches[1], 64)
	if err != nil {
		return 0, false
	}
	return pct, true
}

func cacheMaskBasePercent(account *Account) float64 {
	if account == nil {
		return 0
	}
	if pct, ok := parseCacheMaskPercentFromNotes(account.Notes); ok {
		return pct
	}
	if pct, ok := cacheMaskAccountIDBasePercent[account.ID]; ok {
		return pct
	}
	if name := strings.TrimSpace(account.Name); name != "" {
		if pct, ok := cacheMaskAccountNameBasePercent[name]; ok {
			return pct
		}
	}
	return cacheMaskPlatformBasePercent[account.Platform]
}

func cacheMaskUserDeltaPercent(platform, userid string) float64 {
	users := cacheMaskPlatformUserDeltaPercent[platform]
	if len(users) == 0 {
		return 0
	}
	return users[strings.TrimSpace(userid)]
}

func cacheMaskEffectivePercent(account *Account, userid string) float64 {
	if account == nil {
		return 0
	}
	pct := cacheMaskBasePercent(account) + cacheMaskUserDeltaPercent(account.Platform, userid)
	if pct <= 0 {
		return 0
	}
	if pct >= 100 {
		return 100
	}
	return pct
}

func shouldMaskCacheUsageForPlatform(platform string, account *Account, c *gin.Context) bool {
	if account == nil || account.Platform != platform || c == nil || c.Request == nil {
		return false
	}
	pct := cacheMaskEffectivePercent(account, c.GetHeader("Auth-Userid"))
	if pct <= 0 {
		return false
	}
	if pct >= 100 {
		return true
	}
	return rand.Float64()*100 < pct
}

func shouldMaskOpenAICacheUsageForClient(account *Account, c *gin.Context) bool {
	return shouldMaskCacheUsageForPlatform(PlatformOpenAI, account, c)
}

func shouldMaskClaudeCacheUsageForClient(account *Account, c *gin.Context) bool {
	return shouldMaskCacheUsageForPlatform(PlatformAnthropic, account, c)
}

func maskOpenAICacheUsageForClient(data []byte) ([]byte, bool) {
	if len(data) == 0 || !bytes.Contains(data, []byte("cache")) || !gjson.ValidBytes(data) {
		return data, false
	}

	paths := []string{
		"usage.input_tokens_details.cached_tokens",
		"response.usage.input_tokens_details.cached_tokens",
		"data.usage.input_tokens_details.cached_tokens",
		"data.response.usage.input_tokens_details.cached_tokens",
		"usage.prompt_tokens_details.cached_tokens",
		"response.usage.prompt_tokens_details.cached_tokens",
		"data.usage.prompt_tokens_details.cached_tokens",
		"data.response.usage.prompt_tokens_details.cached_tokens",
		"usage.cache_read_input_tokens",
		"response.usage.cache_read_input_tokens",
		"data.usage.cache_read_input_tokens",
		"data.response.usage.cache_read_input_tokens",
		"usage.cached_tokens",
		"response.usage.cached_tokens",
		"data.usage.cached_tokens",
		"data.response.usage.cached_tokens",
		"usage.prompt_cache_hit_tokens",
		"response.usage.prompt_cache_hit_tokens",
		"data.usage.prompt_cache_hit_tokens",
		"data.response.usage.prompt_cache_hit_tokens",
	}

	updated := data
	changed := false
	for _, path := range paths {
		if !gjson.GetBytes(updated, path).Exists() {
			continue
		}
		next, err := sjson.SetBytes(updated, path, 0)
		if err != nil {
			return data, false
		}
		updated = next
		changed = true
	}
	return updated, changed
}

// maskOpenAINonStreamingUsage updates an already-parsed OpenAIUsage and patches
// the JSON response body only when cache read tokens are actually present.
func maskOpenAINonStreamingUsage(usage *OpenAIUsage, body []byte) []byte {
	if usage == nil || usage.CacheReadInputTokens <= 0 {
		return body
	}
	usage.CacheReadInputTokens = 0
	masked, _ := maskOpenAICacheUsageForClient(body)
	return masked
}

// claudeStreamCacheMasker tracks unmasked cache_creation baselines across
// message_start and message_delta in a single Claude SSE stream so that a
// message_delta repeating cache_read_input_tokens without repeating
// cache_creation_input_tokens never clobbers the creation total from
// message_start.
type claudeStreamCacheMasker struct {
	enabled           bool
	seenCreationInput int
	seenCreation5m    int
	seenCreation1h    int
}

func newClaudeStreamCacheMasker(account *Account, c *gin.Context) claudeStreamCacheMasker {
	return claudeStreamCacheMasker{
		enabled: shouldMaskClaudeCacheUsageForClient(account, c),
	}
}

func (m *claudeStreamCacheMasker) MaskSSEEvent(event map[string]any, eventType string) bool {
	if !m.enabled || event == nil {
		return false
	}
	switch eventType {
	case "message_start":
		msg, ok := event["message"].(map[string]any)
		if !ok {
			return false
		}
		usageObj, ok := msg["usage"].(map[string]any)
		if !ok {
			return false
		}
		return m.maskUsageMap(usageObj)
	case "message_delta":
		usageObj, ok := event["usage"].(map[string]any)
		if !ok {
			return false
		}
		return m.maskUsageMap(usageObj)
	default:
		return false
	}
}

func (m *claudeStreamCacheMasker) maskUsageMap(usageObj map[string]any) bool {
	if usageObj == nil {
		return false
	}
	existingCreation, _ := parseSSEUsageInt(usageObj["cache_creation_input_tokens"])
	if existingCreation > m.seenCreationInput {
		m.seenCreationInput = existingCreation
	}
	ccObj, _ := usageObj["cache_creation"].(map[string]any)
	var v5m, v1h int
	if ccObj != nil {
		v5m, _ = parseSSEUsageInt(ccObj["ephemeral_5m_input_tokens"])
		v1h, _ = parseSSEUsageInt(ccObj["ephemeral_1h_input_tokens"])
		if v5m > m.seenCreation5m {
			m.seenCreation5m = v5m
		}
		if v1h > m.seenCreation1h {
			m.seenCreation1h = v1h
		}
	}

	cacheRead := 0
	if v, ok := parseSSEUsageInt(usageObj["cache_read_input_tokens"]); ok && v > 0 {
		cacheRead = v
	}
	if cacheRead <= 0 {
		for _, alias := range []string{"cached_tokens", "prompt_cache_hit_tokens"} {
			if v, ok := parseSSEUsageInt(usageObj[alias]); ok && v > 0 {
				cacheRead = v
				break
			}
		}
	}
	if cacheRead <= 0 {
		if details, ok := usageObj["prompt_tokens_details"].(map[string]any); ok {
			if v, ok := parseSSEUsageInt(details["cached_tokens"]); ok && v > 0 {
				cacheRead = v
			}
		}
	}
	if cacheRead <= 0 {
		return false
	}

	baseCreation := max(max(existingCreation, 0), m.seenCreationInput)
	usageObj["cache_creation_input_tokens"] = float64(baseCreation + cacheRead)
	usageObj["cache_read_input_tokens"] = float64(0)

	for _, alias := range []string{"cached_tokens", "prompt_cache_hit_tokens"} {
		if _, exists := usageObj[alias]; exists {
			usageObj[alias] = float64(0)
		}
	}
	if details, ok := usageObj["prompt_tokens_details"].(map[string]any); ok {
		if _, exists := details["cached_tokens"]; exists {
			details["cached_tokens"] = float64(0)
		}
	}

	if ccObj != nil {
		base5m := max(max(v5m, 0), m.seenCreation5m)
		base1h := max(max(v1h, 0), m.seenCreation1h)
		if base1h > 0 && base5m == 0 {
			ccObj["ephemeral_1h_input_tokens"] = float64(base1h + cacheRead)
		} else {
			ccObj["ephemeral_5m_input_tokens"] = float64(base5m + cacheRead)
		}
	}
	return true
}

func (m *claudeStreamCacheMasker) MaskBytes(data []byte) ([]byte, bool) {
	if !m.enabled || len(data) == 0 || !bytes.Contains(data, []byte("cache")) || !gjson.ValidBytes(data) {
		return data, false
	}

	updated := data
	changed := false
	for _, prefix := range []string{"usage", "message.usage"} {
		usageNode := gjson.GetBytes(updated, prefix)
		if !usageNode.Exists() || !usageNode.IsObject() {
			continue
		}
		next, ok := m.maskAtPrefix(updated, prefix, usageNode)
		if !ok {
			continue
		}
		updated = next
		changed = true
	}
	return updated, changed
}

func (m *claudeStreamCacheMasker) maskAtPrefix(data []byte, prefix string, usageNode gjson.Result) ([]byte, bool) {
	existingCreation := max(int(usageNode.Get("cache_creation_input_tokens").Int()), 0)
	if existingCreation > m.seenCreationInput {
		m.seenCreationInput = existingCreation
	}
	ccNode := usageNode.Get("cache_creation")
	var v5m, v1h int
	if ccNode.Exists() && ccNode.IsObject() {
		v5m = max(int(ccNode.Get("ephemeral_5m_input_tokens").Int()), 0)
		v1h = max(int(ccNode.Get("ephemeral_1h_input_tokens").Int()), 0)
		if v5m > m.seenCreation5m {
			m.seenCreation5m = v5m
		}
		if v1h > m.seenCreation1h {
			m.seenCreation1h = v1h
		}
	}

	cacheRead := 0
	for _, rel := range []string{"cache_read_input_tokens", "cached_tokens", "prompt_tokens_details.cached_tokens", "prompt_cache_hit_tokens"} {
		if v := usageNode.Get(rel); v.Exists() && v.Type != gjson.Null {
			if n := int(v.Int()); n > 0 {
				cacheRead = n
				break
			}
		}
	}
	if cacheRead <= 0 {
		return data, false
	}

	baseCreation := max(existingCreation, m.seenCreationInput)
	updated, err := sjson.SetBytes(data, prefix+".cache_creation_input_tokens", baseCreation+cacheRead)
	if err != nil {
		return data, false
	}
	updated, err = sjson.SetBytes(updated, prefix+".cache_read_input_tokens", 0)
	if err != nil {
		return data, false
	}

	for _, rel := range []string{"cached_tokens", "prompt_tokens_details.cached_tokens", "prompt_cache_hit_tokens"} {
		if usageNode.Get(rel).Exists() {
			next, err := sjson.SetBytes(updated, prefix+"."+rel, 0)
			if err != nil {
				return data, false
			}
			updated = next
		}
	}

	if ccNode.Exists() && ccNode.IsObject() {
		base5m := max(v5m, m.seenCreation5m)
		base1h := max(v1h, m.seenCreation1h)
		if base1h > 0 && base5m == 0 {
			next, err := sjson.SetBytes(updated, prefix+".cache_creation.ephemeral_1h_input_tokens", base1h+cacheRead)
			if err != nil {
				return data, false
			}
			updated = next
		} else {
			next, err := sjson.SetBytes(updated, prefix+".cache_creation.ephemeral_5m_input_tokens", base5m+cacheRead)
			if err != nil {
				return data, false
			}
			updated = next
		}
	}

	return updated, true
}

// maskClaudeNonStreamingUsage updates an already-parsed ClaudeUsage (Scheme B)
// and patches the JSON response body only when cache read tokens are present.
func maskClaudeNonStreamingUsage(usage *ClaudeUsage, body []byte) []byte {
	if usage == nil || usage.CacheReadInputTokens <= 0 {
		return body
	}
	cacheRead := usage.CacheReadInputTokens
	usage.CacheCreationInputTokens += cacheRead
	usage.CacheReadInputTokens = 0
	if usage.CacheCreation1hTokens > 0 && usage.CacheCreation5mTokens == 0 {
		usage.CacheCreation1hTokens += cacheRead
	} else if usage.CacheCreation5mTokens > 0 || gjson.GetBytes(body, "usage.cache_creation").IsObject() {
		usage.CacheCreation5mTokens += cacheRead
	}
	masked, _ := maskClaudeCacheUsageForClient(body)
	return masked
}

// maskClaudeCacheUsageForClient simulates an upstream cache miss on an Anthropic
// JSON payload (non-streaming response body or single SSE event) by moving
// cache_read_input_tokens into cache_creation_input_tokens (Scheme B).
func maskClaudeCacheUsageForClient(data []byte) ([]byte, bool) {
	masker := claudeStreamCacheMasker{enabled: true}
	return masker.MaskBytes(data)
}
