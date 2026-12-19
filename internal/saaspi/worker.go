package saaspi

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	json "encoding/json/v2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// assets/.gitignore also matches the glob on source-only builds. Release
// builds run the npm build before Go and check TestEmbeddedPi with the SDK.
//
//go:embed assets/*
var assets embed.FS

const bundlePath = "assets/worker.cjs.gz"

// This envelope is private to the pipe to the selected device's worker.
type request struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	BaseURL  string `json:"baseUrl"`
	APIKey   string `json:"apiKey"`
	History  []turn `json:"history"`
	Text     string `json:"text"`
}

func nodePath() (string, error) {
	name := "node"
	if runtime.GOOS == "windows" {
		name = "node.exe"
	}
	if exe, err := os.Executable(); err == nil {
		path := filepath.Join(filepath.Dir(exe), name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return "", ErrWorker
	}
	return path, nil
}

// Materialize only trusted bundled code. Each invocation uses a fresh private
// file, so an existing script in a workspace or state directory is never run.
func (m *Manager) script() (string, error) {
	data, err := assets.Open(bundlePath)
	if err != nil {
		return "", ErrWorker
	}
	defer data.Close()
	r, err := gzip.NewReader(data)
	if err != nil {
		return "", ErrWorker
	}
	defer r.Close()
	f, err := os.CreateTemp(m.dir, ".worker-*.cjs")
	if err != nil {
		return "", ErrWorker
	}
	_, err = io.Copy(f, r)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		os.Remove(f.Name())
		return "", ErrWorker
	}
	return f.Name(), nil
}

func (m *Manager) run(ctx context.Context, req request) (string, error) {
	node, err := nodePath()
	if err != nil {
		return "", err
	}
	script, err := m.script()
	if err != nil {
		return "", err
	}
	defer os.Remove(script)
	raw, err := json.Marshal(req)
	if err != nil {
		return "", ErrInvalid
	}
	cmd := exec.CommandContext(ctx, node, "--no-addons", "--no-global-search-paths",
		"--disallow-code-generation-from-strings", "--max-old-space-size=128", script)
	cmd.Dir = m.dir
	cmd.Env = []string{} // No inherited NODE_OPTIONS, proxy settings or other credentials.
	cmd.Stdin = bytes.NewReader(raw)
	hideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrWorker
	}
	const maxJSON = maxReply*6 + 32
	output, readErr := io.ReadAll(io.LimitReader(stdout, maxJSON+1))
	if readErr != nil || len(output) > maxJSON {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var reply struct {
		Text string `json:"text"`
	}
	if err != nil || readErr != nil || len(output) > maxJSON || json.Unmarshal(output, &reply, json.RejectUnknownMembers(true)) != nil ||
		!validText(reply.Text, maxReply) || strings.Contains(reply.Text, req.APIKey) {
		return "", ErrChat
	}
	return reply.Text, nil
}
