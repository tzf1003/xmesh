package saaspi

import (
	"bufio"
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
	Tools         []ToolSpec `json:"tools,omitzero"`
	Platform      string     `json:"platform,omitzero"`
	DeviceFiles   bool       `json:"deviceFiles,omitzero"`
	MaxCalls      int        `json:"maxCalls,omitzero"`
	Stream        *bool      `json:"stream,omitzero"`
	Protocol      string     `json:"protocol,omitzero"`
	Temperature   *float64   `json:"temperature,omitzero"`
	MaxTokens     int        `json:"maxTokens,omitzero"`
	ContextWindow int        `json:"contextWindow,omitzero"`
	Reasoning     string     `json:"reasoning,omitzero"`
	TimeoutMS     int        `json:"timeoutMs,omitzero"`
	Provider      string     `json:"provider"`
	Model         string     `json:"model"`
	BaseURL       string     `json:"baseUrl"`
	APIKey        string     `json:"apiKey"`
	History       []turn     `json:"history"`
	Text          string     `json:"text"`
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
	return m.stream(ctx, req, nil, nil)
}

func (m *Manager) stream(ctx context.Context, req request, emit func(string), tools *toolTurn) (string, error) {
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
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", ErrWorker
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrWorker
	}
	_, readErr := stdin.Write(append(raw, '\n'))
	if tools == nil {
		stdin.Close()
	}
	var reply string
	if readErr == nil {
		reply, readErr = workerFrames(ctx, stdout, stdin, req.APIKey, emit, tools)
	}
	if readErr != nil {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if readErr == errToolLimit {
		return "", readErr
	}
	if err != nil || readErr != nil {
		return "", ErrChat
	}
	return reply, nil
}

// Hold a trailing credential prefix across frames so even a split provider
// echo cannot reach the management stream. The last frame commits the text.
func readFrames(src io.Reader, key string, emit func(string)) (string, error) {
	return workerFrames(context.Background(), src, nil, key, emit, nil)
}

func workerFrames(ctx context.Context, src io.Reader, dst io.Writer, key string, emit func(string), tools *toolTurn) (string, error) {
	sc := bufio.NewScanner(io.LimitReader(src, 2<<20))
	sc.Buffer(nil, maxReply*6+64)
	var full strings.Builder
	var pending, reply string
	for sc.Scan() {
		var frame struct {
			Delta string    `json:"delta"`
			Text  string    `json:"text"`
			Tool  *toolCall `json:"tool"`
		}
		if reply != "" || json.Unmarshal(sc.Bytes(), &frame, json.RejectUnknownMembers(true)) != nil {
			return "", ErrChat
		}
		if frame.Tool != nil {
			if dst == nil || frame.Delta != "" || frame.Text != "" {
				return "", ErrChat
			}
			answer, err := tools.invoke(ctx, key, *frame.Tool)
			if err != nil {
				return "", err
			}
			raw, err := json.Marshal(answer)
			if err != nil {
				return "", ErrChat
			}
			if _, err := dst.Write(append(raw, '\n')); err != nil {
				return "", ErrChat
			}
			continue
		}
		if (frame.Delta == "") == (frame.Text == "") {
			return "", ErrChat
		}
		if frame.Text != "" {
			if !validText(frame.Text, maxReply) || (key != "" && strings.Contains(frame.Text, key)) || full.String() != frame.Text {
				return "", ErrChat
			}
			reply = frame.Text
			continue
		}
		if full.Len()+len(frame.Delta) > maxReply || strings.ContainsRune(frame.Delta, 0) {
			return "", ErrChat
		}
		full.WriteString(frame.Delta)
		pending += frame.Delta
		if key != "" && strings.Contains(pending, key) {
			return "", ErrChat
		}
		n := max(0, min(len(key)-1, len(pending)))
		for n > 0 && !strings.HasSuffix(pending, key[:n]) {
			n--
		}
		if emit != nil && len(pending) > n {
			emit(pending[:len(pending)-n])
		}
		pending = pending[len(pending)-n:]
	}
	if sc.Err() != nil || reply == "" {
		return "", ErrChat
	}
	if emit != nil && pending != "" {
		emit(pending)
	}
	return reply, nil
}
