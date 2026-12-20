package saaspi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

func presets() result {
	items := []result{}
	for _, entry := range []struct{ id, name string }{
		{"openai", "OpenAI"}, {"anthropic", "Anthropic"}, {"google", "Gemini"}, {"deepseek", "DeepSeek"}, {"openrouter", "OpenRouter"}, {"qwen", "Qwen"}, {"moonshot", "Moonshot"}, {"xai", "xAI"}, {"groq", "Groq"}, {"mistral", "Mistral"}, {"local", "本机服务"}, {"custom", "自定义网关"},
	} {
		protocol, base := saaswire.PiCompletions, providers[entry.id]
		switch entry.id {
		case "anthropic":
			protocol = saaswire.PiAnthropic
		case "google":
			protocol, base = saaswire.PiGoogle, "https://generativelanguage.googleapis.com"
		case "local":
			base = "http://127.0.0.1:11434/v1"
		}
		items = append(items, result{"provider": entry.id, "name": entry.name, "protocol": protocol, "base_url": base, "models": []string{}})
	}
	return result{"presets": items}
}
func apiRoot(p saaswire.PiProfile) string {
	root := strings.TrimSuffix(p.BaseURL, "/")
	u, _ := url.Parse(root)
	switch p.Protocol {
	case saaswire.PiAnthropic:
		if strings.HasSuffix(u.Path, "/v1") {
			return strings.TrimSuffix(root, "/v1")
		}
	case saaswire.PiGoogle:
		if u.Path == "" {
			return root + "/v1beta"
		}
	}
	return root
}

// Discovery is read-only. The resulting IDs become callable only after deploy.
func discover(ctx context.Context, q request) (result, error) {
	root := q.BaseURL
	if q.Protocol == saaswire.PiAnthropic {
		root += "/v1"
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	models := []string{}
	names := map[string]string{}
	seen := map[string]bool{}
	cursor := ""
	truncated := false
	budget := saaswire.MaxMessage - 4096
	for page := 0; page < 16; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, root+"/models", nil)
		if err != nil {
			return nil, ErrInvalid
		}
		switch q.Protocol {
		case saaswire.PiGoogle:
			if q.APIKey != "" {
				req.Header.Set("x-goog-api-key", q.APIKey)
			}
			if cursor != "" {
				req.URL.RawQuery = "pageToken=" + url.QueryEscape(cursor)
			}
		case saaswire.PiAnthropic:
			req.Header.Set("anthropic-version", "2023-06-01")
			if q.APIKey != "" {
				req.Header.Set("x-api-key", q.APIKey)
			}
			if cursor != "" {
				req.URL.RawQuery = "after_id=" + url.QueryEscape(cursor)
			}
		default:
			if q.APIKey != "" {
				req.Header.Set("Authorization", "Bearer "+q.APIKey)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, ErrChat
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || len(body) > 2<<20 {
			return nil, ErrChat
		}
		var data struct {
			Data []struct {
				ID, Name    string
				DisplayName string `json:"display_name"`
			} `json:"data"`
			Models []struct {
				Name, DisplayName          string
				SupportedGenerationMethods []string
			} `json:"models"`
			HasMore       bool   `json:"has_more"`
			LastID        string `json:"last_id"`
			NextPageToken string `json:"nextPageToken"`
		}
		if json.Unmarshal(body, &data) != nil {
			return nil, ErrChat
		}
		add := func(id, name string) {
			if seen[id] || !saaswire.PiModelValid(id) || (q.Protocol == saaswire.PiGoogle && strings.ContainsAny(id, "/:")) || (q.APIKey != "" && strings.Contains(id, q.APIKey)) {
				return
			}
			if !saaswire.PiTitleValid(name) || (q.APIKey != "" && strings.Contains(name, q.APIKey)) {
				name = ""
			}
			raw, _ := json.Marshal(name)
			budget -= 2*len(id) + len(raw) + 12
			if budget < 0 {
				return
			}
			seen[id] = true
			models = append(models, id)
			if name != "" {
				names[id] = name
			}
		}
		next := ""
		if q.Protocol == saaswire.PiGoogle {
			if data.Models == nil {
				return nil, ErrChat
			}
			for _, m := range data.Models {
				if m.SupportedGenerationMethods == nil || slices.Contains(m.SupportedGenerationMethods, "generateContent") {
					add(strings.TrimPrefix(m.Name, "models/"), m.DisplayName)
				}
			}
			next = data.NextPageToken
		} else {
			if data.Data == nil {
				return nil, ErrChat
			}
			for _, m := range data.Data {
				name := m.DisplayName
				if name == "" {
					name = m.Name
				}
				add(m.ID, name)
			}
			if q.Protocol == saaswire.PiAnthropic && data.HasMore {
				next = data.LastID
			}
		}
		if next == "" {
			break
		}
		if next == cursor || len(next) > 2048 || budget < 0 || page == 15 {
			truncated = true
			break
		}
		cursor = next
	}
	return result{"models": models, "model_names": names, "truncated": truncated || budget < 0}, nil
}

func runtimeStatus(ctx context.Context) result {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := assets.ReadFile(bundlePath)
	bundle := err == nil
	out := result{"ok": false, "bundle": bundle, "minimum_node": "22.19.0", "install_url": "https://nodejs.org/en/download"}
	path, err := nodePath()
	if err != nil {
		return out
	}
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = []string{}
	hideWindow(cmd)
	data, err := cmd.Output()
	if err != nil {
		return out
	}
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(string(data)), "v"), ".")
	if len(parts) != 3 {
		return out
	}
	major, e1 := strconv.Atoi(parts[0])
	minor, e2 := strconv.Atoi(parts[1])
	_, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil {
		return out
	}
	out["node_version"] = strings.Join(parts, ".")
	out["ok"] = bundle && (major > 22 || major == 22 && minor >= 19)
	return out
}
