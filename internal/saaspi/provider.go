package saaspi

import (
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Only these IDs can select a credential. The local service has its own key,
// including when it implements the same protocol as a cloud provider.
var providers = map[string]string{
	"openai":            "https://api.openai.com/v1",
	"anthropic":         "https://api.anthropic.com",
	"google":            "https://generativelanguage.googleapis.com/v1beta/openai",
	"deepseek":          "https://api.deepseek.com/v1",
	"openrouter":        "https://openrouter.ai/api/v1",
	"xai":               "https://api.x.ai/v1",
	"groq":              "https://api.groq.com/openai/v1",
	"mistral":           "https://api.mistral.ai/v1",
	"qwen":              "https://dashscope.aliyuncs.com/compatible-mode/v1",
	"moonshot":          "https://api.moonshot.cn/v1",
	"local":             "",
	"openai-compatible": "",
}

var (
	modelID  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*([/:][a-zA-Z0-9][a-zA-Z0-9._-]*)*$`)
	basePath = regexp.MustCompile(`^(/[a-zA-Z0-9_-][a-zA-Z0-9._-]*)*/?$`)
)

func validModel(provider, model string) bool {
	_, ok := providers[provider]
	if !ok || len(model) > 160 || !modelID.MatchString(model) || strings.HasPrefix(model, "sk-") {
		return false
	}
	_, err := netip.ParseAddr(strings.SplitN(model, ":", 2)[0])
	return err != nil
}

func localURL(raw string) string {
	if len(raw) > 1024 || strings.ContainsAny(raw, "%?#\\") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || !basePath.MatchString(u.Path) || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if host := u.Hostname(); host != "localhost" {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() {
			return ""
		}
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
	}
	return strings.TrimSuffix(u.String(), "/")
}

func credentials(provider string) (base, key string, err error) {
	base, ok := providers[provider]
	if !ok {
		return "", "", ErrNotConfigured
	}
	if base == "" {
		provider = "local"
		base = localURL(os.Getenv("XMESH_PI_LOCAL_BASE_URL"))
	}
	key = os.Getenv("XMESH_PI_" + strings.ToUpper(provider) + "_API_KEY")
	if base == "" || len(key) == 0 || len(key) > 4096 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", "", ErrNotConfigured
	}
	return base, key, nil
}
