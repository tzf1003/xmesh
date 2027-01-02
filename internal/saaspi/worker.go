package saaspi

import (
	"bufio"
	"compress/gzip"
	"context"
	"embed"
	json "encoding/json/v2"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
	Tools       []ToolSpec `json:"tools,omitzero"`
	Platform    string     `json:"platform,omitzero"`
	DeviceFiles bool       `json:"deviceFiles,omitzero"`
	MaxCalls    int        `json:"maxCalls,omitzero"`
	Stream      *bool      `json:"stream,omitzero"`
	// Live streams text and tool calls as they happen and keeps partial output.
	Live          bool       `json:"live,omitzero"`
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
	History       []wireTurn `json:"history"`
	Text          string     `json:"text"`
	// Parts replaces Text when the message carries images.
	Parts  []wirePart `json:"parts,omitzero"`
	Vision bool       `json:"vision,omitzero"`
	Files  []wireFile `json:"files,omitzero"`
}

// hasImages reports a request that sends pictures to the provider.
func (r request) hasImages() bool {
	image := func(p wirePart) bool { return p.Type == "image" }
	return slices.ContainsFunc(r.Parts, image) ||
		slices.ContainsFunc(r.History, func(t wireTurn) bool { return slices.ContainsFunc(t.Parts, image) })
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

// spawn runs one worker on the request and hands its pipes to serve. A serve
// error stops the process and is returned unchanged.
func (m *Manager) spawn(ctx context.Context, req request, interactive bool, serve func(io.Reader, io.Writer) error) error {
	node, err := nodePath()
	if err != nil {
		return err
	}
	script, err := m.script()
	if err != nil {
		return err
	}
	defer os.Remove(script)
	raw, err := json.Marshal(req)
	if err != nil {
		return ErrInvalid
	}
	heap := "--max-old-space-size=128"
	if req.hasImages() {
		heap = "--max-old-space-size=256"
	}
	cmd := exec.CommandContext(ctx, node, "--no-addons", "--no-global-search-paths",
		"--disallow-code-generation-from-strings", heap, script)
	cmd.Dir = m.dir
	cmd.Env = []string{} // No inherited NODE_OPTIONS, proxy settings or other credentials.
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return ErrWorker
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrWorker
	}
	_, readErr := stdin.Write(append(raw, '\n'))
	if !interactive {
		stdin.Close()
	}
	if readErr == nil {
		readErr = serve(stdout, stdin)
	}
	if readErr != nil {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if readErr != nil {
		return readErr
	}
	if err != nil {
		return ErrChat
	}
	return nil
}

func (m *Manager) stream(ctx context.Context, req request, emit func(string), tools *toolTurn) (string, error) {
	var reply string
	err := m.spawn(ctx, req, tools != nil, func(stdout io.Reader, stdin io.Writer) (err error) {
		reply, err = workerFrames(ctx, stdout, stdin, req.APIKey, emit, tools)
		return err
	})
	switch {
	case err == nil:
		return reply, nil
	case ctx.Err() != nil, err == ErrWorker, err == ErrInvalid, err == errToolLimit:
		return "", err
	}
	return "", ErrChat
}

// live runs a streaming request and returns how the answer ended, "stop" or
// "length". Text already passed to emit stands even when it returns an error.
func (m *Manager) live(ctx context.Context, req request, emit func(string), tools *toolTurn) (string, error) {
	req.Live = true
	var end string
	err := m.spawn(ctx, req, tools != nil, func(stdout io.Reader, stdin io.Writer) (err error) {
		end, err = liveFrames(ctx, stdout, stdin, req.APIKey, emit, tools)
		return err
	})
	var code codeError
	var refused Refused
	switch {
	case err == nil:
		return end, nil
	case ctx.Err() != nil, err == ErrWorker, err == errToolLimit, errors.As(err, &code), errors.As(err, &refused):
		return "", err
	}
	return "", ErrChat
}

// keyFilter holds back a trailing credential prefix so even a split provider
// echo cannot leave the device. The key is ASCII, so no character is split.
type keyFilter struct {
	key, pending string
	emit         func(string)
}

func (f *keyFilter) add(delta string) bool {
	f.pending += delta
	if f.key != "" && strings.Contains(f.pending, f.key) {
		return false
	}
	n := max(0, min(len(f.key)-1, len(f.pending)))
	for n > 0 && !strings.HasSuffix(f.pending, f.key[:n]) {
		n--
	}
	f.send(len(f.pending) - n)
	return true
}
func (f *keyFilter) flush() { f.send(len(f.pending)) }
func (f *keyFilter) send(n int) {
	if f.emit != nil && n > 0 {
		f.emit(f.pending[:n])
	}
	f.pending = f.pending[n:]
}

// toolFrame runs one requested call and answers the waiting worker.
func toolFrame(ctx context.Context, dst io.Writer, key string, call toolCall, tools *toolTurn) error {
	answer, err := tools.invoke(ctx, key, call)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return ErrChat
	}
	if _, err := dst.Write(append(raw, '\n')); err != nil {
		return ErrChat
	}
	return nil
}

func liveFrames(ctx context.Context, src io.Reader, dst io.Writer, key string, emit func(string), tools *toolTurn) (string, error) {
	sc := bufio.NewScanner(io.LimitReader(src, 64<<20))
	sc.Buffer(nil, maxTurnText*6+64)
	filter := keyFilter{key: key, emit: emit}
	size := 0
	for sc.Scan() {
		var frame struct {
			Delta string    `json:"delta"`
			Tool  *toolCall `json:"tool"`
			End   string    `json:"end"`
			Error string    `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &frame, json.RejectUnknownMembers(true)) != nil {
			return "", ErrChat
		}
		switch {
		case frame.Delta != "":
			size += len(frame.Delta)
			if size > maxTurnText || strings.ContainsRune(frame.Delta, 0) || !filter.add(frame.Delta) {
				return "", ErrChat
			}
		case frame.Tool != nil && dst != nil:
			filter.flush()
			if err := toolFrame(ctx, dst, key, *frame.Tool, tools); err != nil {
				return "", err
			}
		case frame.End == "stop" || frame.End == "length":
			filter.flush()
			return frame.End, nil
		case workerFailures[frame.Error]:
			filter.flush()
			return "", codeError(frame.Error)
		default:
			return "", ErrChat
		}
	}
	return "", ErrChat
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
	var reply string
	filter := keyFilter{key: key, emit: emit}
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
			if err := toolFrame(ctx, dst, key, *frame.Tool, tools); err != nil {
				return "", err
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
		if !filter.add(frame.Delta) {
			return "", ErrChat
		}
	}
	if sc.Err() != nil || reply == "" {
		return "", ErrChat
	}
	filter.flush()
	return reply, nil
}
