package saaswire

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/nacl/box"
)

// PiProfile is the write-only deploy payload. Never put it in a reply or audit entry.
type PiProfile struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Revision       uint64            `json:"revision"`
	Provider       string            `json:"provider"`
	Protocol       string            `json:"protocol"`
	BaseURL        string            `json:"base_url"`
	Models         []string          `json:"models"`
	DefaultModel   string            `json:"default_model,omitempty"`
	ModelNames     map[string]string `json:"model_names,omitempty"`
	Temperature    *float64          `json:"temperature,omitempty"`
	MaxTokens      int               `json:"max_tokens,omitempty"`
	ContextWindow  int               `json:"context_window,omitempty"`
	Reasoning      string            `json:"reasoning,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	Stream         *bool             `json:"stream,omitempty"`
	Concurrency    int               `json:"concurrency,omitempty"`
	Secret         string            `json:"secret,omitempty"`
}

type PiRemove struct {
	ProfileID string `json:"profile_id"`
	Revision  uint64 `json:"revision"`
}
type PiDiscover struct {
	ProfileID string `json:"profile_id"`
}
type PiSessions struct {
	Query     string `json:"query,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	ProfileID string `json:"profile_id,omitempty"`
}
type PiSession struct {
	SessionID string `json:"session_id"`
}
type PiHistory struct {
	SessionID string `json:"session_id"`
	Before    int    `json:"before,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}
type PiRename struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
}
type PiSend struct {
	Regenerate bool   `json:"regenerate,omitempty"`
	ProfileID  string `json:"profile_id"`
	Model      string `json:"model"`
	SessionID  string `json:"session_id,omitempty"`
	Text       string `json:"text"`
}
type PiTest struct {
	ProfileID string `json:"profile_id"`
	Model     string `json:"model"`
}
type PiStop struct {
	RequestID string `json:"request_id"`
}

const (
	PiCompletions = "openai-completions"
	PiResponses   = "openai-responses"
	PiAnthropic   = "anthropic-messages"
	PiGoogle      = "google-generative-ai"
)

var (
	piID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	piModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*([/:][a-zA-Z0-9][a-zA-Z0-9._-]*)*$`)
	piPath  = regexp.MustCompile(`^(/[a-zA-Z0-9_-][a-zA-Z0-9._-]*)*/?$`)
	piLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
)

func PiModelValid(model string) bool {
	if len(model) > 160 || !piModel.MatchString(model) || strings.HasPrefix(model, "sk-") {
		return false
	}
	_, err := netip.ParseAddr(strings.SplitN(model, ":", 2)[0])
	return err != nil
}

// PiBaseURL accepts an API root. The worker owns the method, route and query.
func PiBaseURL(raw string) bool {
	if len(raw) > 1024 || strings.ContainsAny(raw, "%?#\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || !piPath.MatchString(u.Path) {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	host := u.Hostname()
	loop := host == "localhost"
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		loop = ip.IsLoopback()
		if !loop && !ip.IsGlobalUnicast() {
			return false
		}
	} else {
		if len(host) > 253 || strings.ContainsAny(u.Host, "[]") {
			return false
		}
		labels := strings.Split(host, ".")
		for _, label := range labels {
			if !piLabel.MatchString(label) {
				return false
			}
		}
		// Reject alternate numeric IPv4 spellings interpreted by WHATWG URL parsers.
		last := labels[len(labels)-1]
		if strings.IndexFunc(last, func(r rune) bool { return r < '0' || r > '9' }) < 0 || strings.HasPrefix(strings.ToLower(last), "0x") {
			return false
		}
	}
	return u.Scheme == "https" || (u.Scheme == "http" && loop)
}
func PiTitleValid(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= 240 && strings.IndexFunc(s, unicode.IsControl) < 0
}
func (p PiProfile) Valid() bool {
	if !piID.MatchString(p.ID) || p.ID == "legacy" || !piID.MatchString(p.Provider) ||
		!PiTitleValid(p.Name) || p.Revision == 0 || p.Revision >= 1<<53 ||
		!PiBaseURL(p.BaseURL) || len(p.Models) == 0 || len(p.Models) > 32 {
		return false
	}
	switch p.Protocol {
	case PiCompletions, PiResponses, PiAnthropic, PiGoogle:
	default:
		return false
	}
	if len(p.Secret) > 4096 || strings.IndexFunc(p.Secret, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return false
	}
	seen := map[string]bool{}
	for _, m := range p.Models {
		if seen[m] || !PiModelValid(m) || (p.Protocol == PiGoogle && strings.ContainsAny(m, "/:")) {
			return false
		}
		seen[m] = true
	}
	if p.DefaultModel != "" && !seen[p.DefaultModel] {
		return false
	}
	for model, name := range p.ModelNames {
		if !seen[model] || !PiTitleValid(name) {
			return false
		}
	}
	if p.Temperature != nil && (*p.Temperature < 0 || *p.Temperature > 2 || (p.Protocol == PiAnthropic && *p.Temperature > 1)) {
		return false
	}
	switch p.Reasoning {
	case "", "off", "minimal", "low", "medium", "high", "xhigh":
	default:
		return false
	}
	if p.MaxTokens < 0 || p.MaxTokens > 32768 || p.ContextWindow < 0 || p.ContextWindow > 2097152 ||
		p.TimeoutSeconds < 0 || p.TimeoutSeconds > 75 || p.Concurrency < 0 || p.Concurrency > 8 {
		return false
	}
	return p.ContextWindow == 0 || p.ContextWindow > p.OutputTokens()+128
}
func (p PiProfile) OutputTokens() int {
	if p.MaxTokens > 0 {
		return p.MaxTokens
	}
	return 2048
}

// ParsePi validates both ends of the authenticated owner channel. Legacy
// pi.configure/chat/reset continue to use Command.Parse.
func ParsePi(cmd Command) any {
	if len(cmd.Input) > MaxMessage {
		return nil
	}
	switch cmd.Action {
	case "pi.deploy":
		var sealed PiSealed
		if Decode(cmd.Input, &sealed) && len(sealed.Sealed) > box.AnonymousOverhead && len(sealed.Sealed) <= 96<<10 {
			return sealed
		}
	case "pi.remove":
		var p PiRemove
		if Decode(cmd.Input, &p) && piID.MatchString(p.ProfileID) && p.Revision > 0 && p.Revision < 1<<53 {
			return p
		}
	case "pi.profiles", "pi.presets", "pi.runtime", "pi.public_key":
		var p struct{}
		if Decode(cmd.Input, &p) {
			return p
		}
	case "pi.discover", "pi.models":
		var p PiDiscover
		if Decode(cmd.Input, &p) && piID.MatchString(p.ProfileID) {
			return p
		}
	case "pi.sessions":
		var p PiSessions
		if Decode(cmd.Input, &p) && p.Offset >= 0 && p.Limit >= 0 && p.Limit <= 100 && len(p.Query) <= 240 && (p.ProfileID == "" || piID.MatchString(p.ProfileID)) {
			return p
		}
	case "pi.history":
		var p PiHistory
		if Decode(cmd.Input, &p) && piID.MatchString(p.SessionID) && p.Before >= 0 && p.Limit >= 0 && p.Limit <= 256 {
			return p
		}
	case "pi.delete":
		var p PiSession
		if Decode(cmd.Input, &p) && piID.MatchString(p.SessionID) {
			return p
		}
	case "pi.rename":
		var p PiRename
		if Decode(cmd.Input, &p) && piID.MatchString(p.SessionID) && PiTitleValid(p.Title) {
			return p
		}
	case "pi.send":
		var p PiSend
		if !Decode(cmd.Input, &p) || !piID.MatchString(p.ProfileID) ||
			(p.Model != "" && !PiModelValid(p.Model)) || (p.SessionID != "" && !piID.MatchString(p.SessionID)) ||
			len(p.Text) > 16384 || strings.ContainsRune(p.Text, 0) {
			return nil
		}
		if p.Regenerate {
			if p.Text != "" || p.SessionID == "" {
				return nil
			}
		} else if strings.TrimSpace(p.Text) == "" {
			return nil
		}
		return p
	case "pi.test":
		var p PiTest
		if Decode(cmd.Input, &p) && piID.MatchString(p.ProfileID) && (p.Model == "" || PiModelValid(p.Model)) {
			return p
		}
	case "pi.stop":
		var p PiStop
		if Decode(cmd.Input, &p) && piID.MatchString(p.RequestID) {
			return p
		}
	}
	return nil
}

// PiSealed carries the entire profile under the public key returned by the
// selected device. Sender authentication is provided by the owner channel.
type PiSealed struct {
	Sealed []byte `json:"sealed"`
}

func SealPi(p PiProfile, publicKey []byte) (PiSealed, error) {
	if !p.Valid() || len(publicKey) != 32 {
		return PiSealed{}, errors.New("invalid Pi deployment")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return PiSealed{}, err
	}
	sealed, err := box.SealAnonymous(nil, raw, (*[32]byte)(publicKey), rand.Reader)
	return PiSealed{Sealed: sealed}, err
}
