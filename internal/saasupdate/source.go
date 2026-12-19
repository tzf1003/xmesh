package saasupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	githubRoot = "https://github.com/tzf1003/xmesh/releases/download"
	githubAPI  = "https://api.github.com/repos/tzf1003/xmesh/releases"
)

type source struct {
	offline, root string
	http          *http.Client
}

func newSource(offline, root string) (source, error) {
	if offline != "" {
		if root != "" {
			return source{}, errors.New("--offline 和 --base-url 只能选一项")
		}
		return source{offline: offline}, nil
	}
	if root == "" {
		root = channelRoot
	}
	if root == "" {
		root = githubRoot
	}
	root = strings.TrimSuffix(root, "/")
	u, err := url.Parse(root)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(root, "?#\\") {
		return source{}, errors.New("请指定 HTTPS 发布目录")
	}
	return source{root: root, http: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("发布下载重定向无效")
		}
		return nil
	}}}, nil
}

// Only locally constructed asset names are accepted. GitHub's expiring
// redirect URLs and their query strings must stay out of diagnostics.
func (s source) open(ctx context.Context, path string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.offline != "" {
		name := filepath.Join(s.offline, path)
		st, err := os.Lstat(name)
		if err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("请检查离线文件 %s", path)
		}
		return os.Open(name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, errors.New("发布地址无效")
	}
	req.Header.Set("User-Agent", "xmesh-saas-update")
	resp, err := s.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("下载失败，请核对网络和 HTTPS 证书")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("发布服务返回 HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (s source) read(ctx context.Context, path string, limit int64) ([]byte, error) {
	body, err := s.open(ctx, path)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("发布元数据下载失败或超出大小限制")
	}
	return data, nil
}

func (s source) newest(ctx context.Context) (string, error) {
	var best string
	for page := 1; page <= 10; page++ {
		data, err := s.read(ctx, fmt.Sprintf("%s?per_page=100&page=%d", githubAPI, page), 16<<20)
		if err != nil {
			return "", err
		}
		var list []struct {
			Tag        string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		if json.Unmarshal(data, &list) != nil {
			return "", errManifest
		}
		for _, r := range list {
			v, ok := strings.CutPrefix(r.Tag, "saas-")
			if ok && !r.Draft && r.Prerelease && validVersion(v) && (best == "" || compare(v, best) > 0) {
				best = v
			}
		}
		if len(list) < 100 {
			break
		}
	}
	if best == "" {
		return "", errors.New("未找到 SaaS 预发布版本，请用 --version 指定版本")
	}
	return best, nil
}

func (s source) path(version, name string) string {
	if s.offline != "" {
		return name
	}
	if version == "" {
		return s.root + "/" + name
	}
	return s.root + "/saas-" + version + "/" + name
}

func (s source) resolve(ctx context.Context, version, key string) (Manifest, error) {
	if version != "" && !validVersion(version) {
		return Manifest{}, errManifest
	}
	if version == "" && s.root == githubRoot {
		var err error
		version, err = s.newest(ctx)
		if err != nil {
			return Manifest{}, err
		}
	}
	raw, err := s.read(ctx, s.path(version, manifestFile), maxManifest)
	if err != nil {
		return Manifest{}, err
	}
	sig, err := s.read(ctx, s.path(version, manifestFile+".sig"), maxSignature)
	if err != nil {
		return Manifest{}, err
	}
	m, err := VerifyManifest(raw, sig, key)
	if err != nil {
		return Manifest{}, err
	}
	if version != "" && m.Version != version {
		return Manifest{}, errManifest
	}
	return m, nil
}
