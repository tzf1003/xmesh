package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/tzf1003/xmesh/internal/hostwire"
)

var (
	connectCode       = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	errConnectExpired = errors.New("配对码已过期或失效，请重新运行 xmesh connect")
	errConnectReply   = errors.New("平台返回的配对信息无效")
)

type connectChallenge struct {
	Code       string    `json:"code"`
	DeviceCode string    `json:"device_code"`
	ExpiresAt  time.Time `json:"expires_at"`
	Interval   int       `json:"interval"`
}

type connectApproval struct {
	Pending bool   `json:"pending"`
	URL     string `json:"url"`
	Email   string `json:"email"`
}

// The anonymous HTTPS exchange uses the system roots. The confirmed device
// SPKI belongs to the subsequent hostclient connection, possibly behind a proxy.
func pairConnect(ctx context.Context, server string, out io.Writer, transport http.RoundTripper) (hostwire.Link, string, error) {
	client := &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	var empty hostwire.Link
	var challenge connectChallenge
	status, err := connectPost(ctx, client, server+"/v1/connect/start", struct{}{}, &challenge)
	if err != nil {
		return empty, "", err
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(challenge.DeviceCode)
	if status != http.StatusCreated || !connectCode.MatchString(challenge.Code) || err != nil || len(key) != 32 ||
		len(challenge.DeviceCode) != 43 || challenge.Interval != 2 || challenge.ExpiresAt.IsZero() {
		return empty, "", errConnectReply
	}
	if !time.Now().Before(challenge.ExpiresAt) {
		return empty, "", errConnectExpired
	}
	if _, err := fmt.Fprintf(out, "配对码: %s\n请在 %s 的控制台输入配对码并确认授权。\n", challenge.Code, server); err != nil {
		return empty, "", err
	}
	poll, cancel := context.WithDeadline(ctx, challenge.ExpiresAt)
	defer cancel()
	body := map[string]string{"device_code": challenge.DeviceCode}
	for {
		select {
		case <-poll.Done():
			return empty, "", errConnectExpired
		case <-time.After(time.Duration(challenge.Interval) * time.Second):
		}
		var reply connectApproval
		status, err = connectPost(poll, client, server+"/v1/connect/poll", body, &reply)
		if poll.Err() != nil || !time.Now().Before(challenge.ExpiresAt) {
			return empty, "", errConnectExpired
		}
		if err != nil {
			return empty, "", err
		}
		if status == http.StatusAccepted && reply.Pending && reply.URL == "" && reply.Email == "" {
			continue
		}
		if status != http.StatusOK || reply.Pending || !strings.HasPrefix(reply.URL, "xmesh://bind?") {
			return empty, "", errConnectReply
		}
		link, err := hostwire.ParseLink(reply.URL)
		if err != nil || !strings.EqualFold(link.Server, server) {
			return empty, "", errors.New("绑定链接无效或与指定的平台地址不一致")
		}
		address, err := mail.ParseAddress(reply.Email)
		if err != nil || address.Name != "" || address.Address != reply.Email || len(reply.Email) > 254 ||
			!connectPrintable(reply.Email) || strings.Contains(reply.Email, link.Token) || strings.Contains(reply.Email, challenge.DeviceCode) ||
			strings.Contains(link.FP, challenge.DeviceCode) || strings.Contains(link.Token, challenge.DeviceCode) {
			return empty, "", errConnectReply
		}
		return link, reply.Email, nil
	}
}

func connectPrintable(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) == -1
}

// Neither raw HTTP errors nor server-provided diagnostics are safe to echo.
func connectPost(ctx context.Context, client *http.Client, endpoint string, body, result any) (int, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, errors.New("平台地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, errors.New("无法安全连接平台，请检查 HTTPS 地址、系统信任的证书和网络")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusGone:
		return 0, errConnectExpired
	case http.StatusCreated, http.StatusAccepted, http.StatusOK:
		const limit = 16 << 10
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(data) > limit || json.Unmarshal(data, result, json.RejectUnknownMembers(true)) != nil {
			return 0, errConnectReply
		}
		return resp.StatusCode, nil
	default:
		return 0, fmt.Errorf("平台配对失败（HTTP %d）", resp.StatusCode)
	}
}
