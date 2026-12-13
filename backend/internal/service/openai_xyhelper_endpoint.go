package service

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func setOpenAIUpstreamHost(req *http.Request) {
	if req != nil && req.URL != nil {
		req.Host = req.URL.Host
	}
}

func openAIOAuthUpstreamURL(cfg *config.Config, path, fallbackURL string) string {
	if cfg == nil {
		return fallbackURL
	}
	return openAIOAuthUpstreamURLFromBase(cfg.XYHelperEndpoint, path, fallbackURL)
}

func openAIOAuthUpstreamURLFromBase(baseURL, path, fallbackURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return fallbackURL
	}
	return base + path
}

func openAIOAuthImagesURL(cfg *config.Config, direct bool, targetURL string) string {
	if !direct {
		return openAIOAuthUpstreamURL(cfg, "/backend-api/codex/responses", chatgptCodexURL)
	}
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed == nil {
		return targetURL
	}
	return openAIOAuthUpstreamURL(cfg, parsed.Path, targetURL)
}

func (s *OpenAIGatewayService) openAIOAuthResponsesURL() string {
	if s == nil {
		return chatgptCodexURL
	}
	return openAIOAuthUpstreamURL(s.cfg, "/backend-api/codex/responses", chatgptCodexURL)
}
