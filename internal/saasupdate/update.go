package saasupdate

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const usage = `xmesh-saas update [--check] [--version v0.1.0-saas.1] [--offline 目录 | --base-url HTTPS发布根目录]
默认查找最新的 SaaS 预发布版本，--check 仅核对签名清单与版本。
更新完成后重新运行 xmesh-saas connect --server https://平台域名。`

const platform = runtime.GOOS + "-" + runtime.GOARCH

func executableName() string {
	if runtime.GOOS == "windows" {
		return "xmesh-saas.exe"
	}
	return "xmesh-saas"
}

func installPath() (string, error) {
	root, err := os.UserHomeDir()
	parts := []string{".local", "bin"}
	if runtime.GOOS == "windows" {
		root, err = os.Getenv("LOCALAPPDATA"), nil
		parts = []string{"Programs", "xmesh-saas"}
	}
	if err != nil || !filepath.IsAbs(root) {
		return "", errors.New("无法确定用户安装目录")
	}
	for _, part := range parts {
		root = filepath.Join(root, part)
		if st, err := os.Lstat(root); !os.IsNotExist(err) && (err != nil || !st.IsDir()) {
			return "", errConflict
		}
	}
	return filepath.Join(root, executableName()), nil
}

// Run handles both updates of a running CLI and installation by a verified
// bootstrap executable. The latter may only publish its own signed bytes to
// the fixed per-user location.
func Run(ctx context.Context, version string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "")
	install := fs.Bool("install", false, "")
	pin := fs.String("version", "", "")
	offline := fs.String("offline", "", "")
	base := fs.String("base-url", "", "")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, usage)
		return err
	}
	if err != nil || fs.NArg() != 0 || !validVersion(version) || (*pin != "" && !validVersion(*pin)) || (*install && (*check || *offline == "" || *pin != version)) {
		return errors.New(usage)
	}
	key, err := parseKey(publisherKey)
	if err != nil {
		return errors.New("客户端缺少受信任的 SaaS 发布公钥，请使用已配置公钥的构建")
	}
	s, err := newSource(*offline, *base)
	if err != nil {
		return err
	}
	m, err := s.resolve(ctx, *pin, publisherKey)
	if err != nil {
		return err
	}
	a, err := m.client(platform)
	if err != nil {
		return err
	}
	if compare(m.Version, version) < 0 {
		return errRollback
	}
	if *check {
		_, err = fmt.Fprintf(out, "当前版本 %s，已验签的目标版本 %s，平台 %s\n", version, m.Version, platform)
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	target := exe
	if *install {
		target, err = installPath()
		if err != nil {
			return err
		}
		if !matches(exe, a) {
			return errors.New("安装程序与已签名的客户端不匹配")
		}
	}
	if filepath.Base(target) != executableName() {
		return errors.New("请在 xmesh-saas 的安装路径运行更新")
	}
	p := publication{target: target, asset: a, version: m.Version, publisher: fmt.Sprintf("%x", sha256.Sum256(key.Marshal())), probe: probe}
	if !*install {
		p.running = version
	}
	if err = p.apply(ctx, s); err != nil {
		return err
	}
	if *install {
		_, err = fmt.Fprintln(out, target)
	} else {
		_, err = fmt.Fprintf(out, "已校验 %s %s，路径 %s。下次启动时生效。\n", executableName(), m.Version, target)
	}
	return err
}

func isClient(path string) bool {
	info, err := buildinfo.ReadFile(path)
	if err != nil || info.Path != "github.com/tzf1003/xmesh/cmd/xmesh-saas" {
		return false
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	return settings["GOOS"] == runtime.GOOS && settings["GOARCH"] == runtime.GOARCH
}

func probe(ctx context.Context, path, version string) error {
	bad := errors.New("客户端平台、命令或版本验证失败")
	if !isClient(path) {
		return bad
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil || strings.TrimSpace(string(b)) != "xmesh-saas "+version {
		return bad
	}
	return nil
}

func matches(path string, a Asset) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != a.Size {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, a.Size+1))
	return err == nil && n == a.Size && fmt.Sprintf("%x", h.Sum(nil)) == a.SHA256
}
