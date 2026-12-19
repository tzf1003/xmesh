package saaslogin

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

var (
	errCallback = errors.New("无法接收本机浏览器授权回调")
	errBrowser  = errors.New("无法打开浏览器，请在有桌面会话的环境中登录")
)

type callback struct {
	listener net.Listener
	redirect string
	issuer   string
	state    string
	done     atomic.Bool
	code     chan string // an empty code means the user declined
}

func newCallback(issuer, state string) (*callback, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errCallback
	}
	return &callback{listener: l, redirect: "http://" + l.Addr().String() + "/callback",
		issuer: issuer, state: state, code: make(chan string, 1)}, nil
}

func (c *callback) close() { c.listener.Close() }

// Invalid requests leave the pending login intact. Only a single, unambiguous
// response from this authorization attempt may consume it.
func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	q, err := url.ParseQuery(r.URL.RawQuery)
	origin, _, _ := strings.Cut(c.issuer, "/t/")
	origins := r.Header.Values("Origin")
	ok := len(q["code"]) == 1 && opaque.MatchString(q.Get("code")) && !q.Has("error")
	denied := len(q["error"]) == 1 && q.Get("error") != "" && !q.Has("code")
	if err != nil || r.Method != http.MethodGet || r.Host != c.listener.Addr().String() || r.URL.IsAbs() || r.URL.EscapedPath() != "/callback" ||
		len(origins) > 1 || len(origins) == 1 && origins[0] != origin ||
		len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(c.state)) != 1 ||
		len(q["iss"]) != 1 || q.Get("iss") != c.issuer || !(ok || denied) || !c.done.CompareAndSwap(false, true) {
		http.Error(w, "授权回调无效，请返回授权页面。", http.StatusBadRequest)
		return
	}
	io.WriteString(w, "已收到授权结果，请返回 XMesh 连接器。")
	c.code <- q.Get("code")
}

func (c *callback) wait(ctx context.Context, open func(context.Context, string) error, target string, out io.Writer) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	server := &http.Server{Handler: c, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		MaxHeaderBytes: 8 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	server.SetKeepAlivesEnabled(false)
	stopped := make(chan struct{})
	go func() {
		server.Serve(c.listener)
		close(stopped)
	}()
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if server.Shutdown(stop) != nil {
			server.Close()
		}
		<-stopped
	}()
	if out != nil {
		io.WriteString(out, "请在浏览器中核对平台、租户和权限并授权 XMesh 连接器。\n")
	}
	if err := open(ctx, target); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errBrowser
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-stopped:
		return "", errCallback
	case code := <-c.code:
		if code == "" {
			return "", errDenied
		}
		return code, nil
	}
}
