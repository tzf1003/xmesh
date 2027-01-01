package saaspi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // Header checks of uploaded images.
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shirou/gopsutil/v4/disk"
	"github.com/tzf1003/xmesh/internal/privdir"
	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Attachments live beside the conversations, under names older Agents never
// read: files/<id>/ holds the parts of one upload and files-<session>.json says
// which turn of a conversation carries which of them. The thread, chat and
// draft files stay exactly as older Agents decode them.
const (
	attachDir  = "files"
	maxUploads = 64
	// Only an image this small is sent to a model.
	maxViewEdge  = 2000
	maxThumbEdge = 320
	unsentTTL    = 24 * time.Hour
	sweepEvery   = 10 * time.Minute
	// One message may give a model this many images.
	maxImages     = 20
	maxImageBytes = 12 << 20
	// A longer line is read as several, so every byte of a file stays reachable.
	maxLine = 2 << 10
)

// Variables so tests can fill the store.
var (
	maxStore int64 = 2 << 30
	minFree  int64 = 1 << 30
)

var (
	errAttachMissing = codeError("pi_attachment_missing")
	errAttachLimit   = codeError("pi_attachment_limit")
	errAttachInvalid = codeError("pi_attachment_invalid")
	errAttachFull    = codeError("pi_attachment_full")
	errContextSmall  = codeError("pi_context_small")
)

var (
	attachmentName = regexp.MustCompile(`^[0-9a-f]{32}$`)
	extension      = regexp.MustCompile(`^[a-z0-9]{1,8}$`)
)

type fileMeta struct {
	Name  string            `json:"name"`
	Kind  string            `json:"kind"`
	Size  int               `json:"size"`
	Parts []saaswire.PiPart `json:"parts"`
	// Lines counts the readable lines of a text attachment.
	Lines int `json:"lines,omitzero"`
	// Session is the conversation that used the upload. Empty until it is sent.
	Session string    `json:"session,omitzero"`
	Created time.Time `json:"created"`
}

type attachment struct {
	id string
	fileMeta
	dir string
}

type upload struct {
	mu   sync.Mutex
	meta fileMeta
	got  [][]bool
	left int
	gone bool
}

type store struct {
	mu      sync.Mutex
	uploads map[string]*upload
	// read marks uploads already downloaded once, for the audit log.
	read  map[string]bool
	swept time.Time
}

type turnFiles struct {
	Attachments []string `json:"attachments"`
	// Auto marks a message whose saved text only names its files.
	Auto bool `json:"auto,omitzero"`
}

type sessionFiles struct {
	Turns map[string]turnFiles `json:"turns"`
}

func sessionFilesName(session string) string { return "files-" + session + ".json" }

// fileName never uses what the browser called the file, beyond a plain extension.
func (f fileMeta) fileName(part int) string {
	if f.Parts[part].Role != saaswire.PiOriginal {
		return fmt.Sprintf("p%d", part)
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(f.Name), "."))
	if !extension.MatchString(ext) {
		ext = "bin"
	}
	return "original." + ext
}

func (f fileMeta) part(role string) int {
	return slices.IndexFunc(f.Parts, func(p saaswire.PiPart) bool { return p.Role == role })
}

// textPart is the part a model reads as text, or -1.
func (f fileMeta) textPart() int {
	if i := f.part(saaswire.PiText); i >= 0 {
		return i
	}
	if f.Kind == "text" {
		return f.part(saaswire.PiOriginal)
	}
	return -1
}

// imageParts lists what a model sees, in page order.
func (f fileMeta) imageParts() []int {
	var out []int
	switch f.Kind {
	case "image":
		if i := f.part(saaswire.PiView); i >= 0 {
			return []int{i}
		}
		return []int{f.part(saaswire.PiOriginal)}
	case "pdf":
		for i, p := range f.Parts {
			if p.Role == saaswire.PiPage {
				out = append(out, i)
			}
		}
		slices.SortFunc(out, func(a, b int) int { return f.Parts[a].Page - f.Parts[b].Page })
	}
	return out
}

func (a attachment) path(part int) string { return filepath.Join(a.dir, a.fileName(part)) }

// view describes an attachment to the console. Part numbers are positions.
func (a attachment) view() result {
	parts := make([]result, len(a.Parts))
	pages := 0
	for i, p := range a.Parts {
		parts[i] = result{"role": p.Role, "type": p.Type, "size": p.Size}
		if p.Role == saaswire.PiPage {
			parts[i]["page"] = p.Page
			pages++
		}
	}
	out := result{"id": a.id, "name": a.Name, "kind": a.Kind, "size": a.Size, "parts": parts}
	if a.Kind == "image" {
		if p := a.Parts[a.imageParts()[0]]; p.Width > 0 {
			out["width"], out["height"] = p.Width, p.Height
		}
	}
	if pages > 0 {
		out["pages"] = pages
	}
	return out
}

// attachmentDir checks every directory on the way, so a link cannot redirect
// an upload out of the private state.
func (m *Manager) attachmentDir(id string, create bool) (string, error) {
	if !attachmentName.MatchString(id) {
		return "", ErrInvalid
	}
	root := filepath.Join(m.dir, attachDir)
	dir := filepath.Join(root, id)
	for _, path := range []string{root, dir} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) && create {
			if privdir.Ensure(path) != nil {
				return "", ErrState
			}
			continue
		}
		if os.IsNotExist(err) {
			return dir, os.ErrNotExist
		}
		if err != nil || !info.IsDir() {
			return "", ErrState
		}
	}
	return dir, nil
}

// attachment loads a finished upload.
func (m *Manager) attachment(id string) (attachment, error) {
	a := attachment{id: id}
	dir, err := m.attachmentDir(id, false)
	if err == nil {
		a.dir = dir
		err = m.load(filepath.Join(attachDir, id, "meta.json"), maxState, &a.fileMeta)
	}
	if errors.Is(err, os.ErrNotExist) {
		return a, errAttachMissing
	}
	if err != nil || a.part(saaswire.PiOriginal) < 0 || !saaswire.PiTitleValid(a.Name) {
		return a, ErrState
	}
	return a, nil
}

func (m *Manager) saveMeta(ctx context.Context, id string, meta fileMeta) error {
	return m.save(ctx, filepath.Join(attachDir, id, "meta.json"), meta, maxState)
}

// openFile opens one stored part without following links.
func openFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil || !regular(info) {
		return nil, ErrState
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrState
	}
	return f, nil
}

func sameUpload(a fileMeta, b saaswire.PiAttachBegin) bool {
	return a.Name == b.Name && a.Kind == b.Kind && a.Size == b.Size &&
		slices.EqualFunc(a.Parts, b.Parts, func(x, y saaswire.PiPart) bool {
			return x.Role == y.Role && x.Type == y.Type && x.Size == y.Size && x.SHA256 == y.SHA256 && x.Page == y.Page
		})
}

func chunks(size int) int { return (size + saaswire.PiChunk - 1) / saaswire.PiChunk }

func (u *upload) status(ready bool) result {
	received := make([][]int, len(u.got))
	for part, got := range u.got {
		received[part] = []int{}
		for index, ok := range got {
			if ok || ready {
				received[part] = append(received[part], index)
			}
		}
	}
	return result{"chunk": saaswire.PiChunk, "received": received, "ready": ready}
}

func newUpload(meta fileMeta) *upload {
	u := &upload{meta: meta, got: make([][]bool, len(meta.Parts))}
	for i, p := range meta.Parts {
		u.got[i] = make([]bool, chunks(p.Size))
		u.left += len(u.got[i])
	}
	return u
}

// attachBegin reports what an upload still needs. The caller holds the state lock.
func (m *Manager) attachBegin(ctx context.Context, in saaswire.PiAttachBegin) (result, error) {
	// A conversation cut off by a crash comes back before anything is judged an orphan.
	m.recover(ctx)
	m.sweep()
	stored, err := m.attachment(in.AttachmentID)
	switch {
	case err == nil:
		if !sameUpload(stored.fileMeta, in) {
			return nil, errConflict
		}
		return newUpload(stored.fileMeta).status(true), nil
	case !errors.Is(err, errAttachMissing):
		return nil, err
	}
	// An upload's own lock is never taken while holding the store's.
	if u := m.pendingUpload(in.AttachmentID); u != nil {
		u.mu.Lock()
		defer u.mu.Unlock()
		if !sameUpload(u.meta, in) {
			return nil, errConflict
		}
		return u.status(false), nil
	}
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	if len(m.files.uploads) >= maxUploads {
		return nil, errBusy
	}
	var need int64
	for _, p := range in.Parts {
		need += int64(p.Size)
	}
	used := m.stored()
	for _, u := range m.files.uploads {
		for _, p := range u.meta.Parts {
			used += int64(p.Size)
		}
	}
	if used+need > maxStore {
		return nil, errAttachFull
	}
	// An unreadable figure does not block uploads. Writing still fails safely.
	if usage, err := disk.UsageWithContext(ctx, m.dir); err == nil && int64(min(usage.Free, 1<<62))-need < minFree {
		return nil, errAttachFull
	}
	dir, err := m.attachmentDir(in.AttachmentID, false)
	if err == nil {
		// Left over from an upload this process no longer knows about.
		if os.RemoveAll(dir) != nil {
			return nil, ErrState
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if _, err := m.attachmentDir(in.AttachmentID, true); err != nil {
		return nil, err
	}
	u := newUpload(fileMeta{Name: in.Name, Kind: in.Kind, Size: in.Size, Parts: slices.Clone(in.Parts), Created: time.Now().UTC()})
	if m.files.uploads == nil {
		m.files.uploads = map[string]*upload{}
	}
	m.files.uploads[in.AttachmentID] = u
	return u.status(false), nil
}

// stored sums the finished uploads.
func (m *Manager) stored() (total int64) {
	entries, _ := os.ReadDir(filepath.Join(m.dir, attachDir))
	for _, e := range entries {
		dir := filepath.Join(m.dir, attachDir, e.Name())
		if _, err := os.Lstat(filepath.Join(dir, "meta.json")); err != nil {
			continue
		}
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			if info, err := f.Info(); err == nil {
				total += info.Size()
			}
		}
	}
	return total
}

func (m *Manager) pendingUpload(id string) *upload {
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	return m.files.uploads[id]
}

// drop forgets an unfinished upload and removes what it wrote.
func (m *Manager) drop(id string, u *upload) {
	u.gone = true
	if dir, err := m.attachmentDir(id, false); err == nil {
		_ = os.RemoveAll(dir)
	}
	m.files.mu.Lock()
	defer m.files.mu.Unlock()
	if m.files.uploads[id] == u {
		delete(m.files.uploads, id)
	}
}

func (m *Manager) attachChunk(ctx context.Context, in saaswire.PiAttachChunk) (result, error) {
	u := m.pendingUpload(in.AttachmentID)
	if u == nil {
		// A repeat of the last chunk finds the finished upload.
		if _, err := m.attachment(in.AttachmentID); err != nil {
			return nil, err
		}
		return result{"ready": true}, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.gone {
		return nil, errAttachMissing
	}
	if in.Part >= len(u.got) || in.Index >= len(u.got[in.Part]) ||
		len(in.Data) != min(saaswire.PiChunk, u.meta.Parts[in.Part].Size-in.Index*saaswire.PiChunk) {
		return nil, errAttachInvalid
	}
	if u.got[in.Part][in.Index] {
		return result{"ready": u.left == 0}, nil
	}
	dir, err := m.attachmentDir(in.AttachmentID, false)
	if err != nil {
		m.drop(in.AttachmentID, u)
		return nil, errAttachMissing
	}
	path := filepath.Join(dir, fmt.Sprintf("u%d", in.Part))
	if info, err := os.Lstat(path); err == nil && !regular(info) {
		return nil, ErrState
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, errAttachFull
	}
	_, err = f.WriteAt(in.Data, int64(in.Index)*saaswire.PiChunk)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return nil, errAttachFull
	}
	u.got[in.Part][in.Index] = true
	if u.left--; u.left > 0 {
		return result{"ready": false}, nil
	}
	if err := m.finishUpload(ctx, in.AttachmentID, dir, u); err != nil {
		m.drop(in.AttachmentID, u)
		return nil, err
	}
	m.files.mu.Lock()
	delete(m.files.uploads, in.AttachmentID)
	m.files.mu.Unlock()
	return result{"ready": true}, nil
}

// finishUpload accepts the parts only when each is exactly what was announced.
func (m *Manager) finishUpload(ctx context.Context, id, dir string, u *upload) error {
	meta := u.meta
	meta.Parts = slices.Clone(meta.Parts)
	text, images := meta.textPart(), meta.imageParts()
	for i := range meta.Parts {
		p := &meta.Parts[i]
		f, err := openFile(filepath.Join(dir, fmt.Sprintf("u%d", i)))
		if err != nil {
			return errAttachInvalid
		}
		err = func() error {
			defer f.Close()
			sum := sha256.New()
			if n, err := io.Copy(sum, f); err != nil || n != int64(p.Size) || hex.EncodeToString(sum.Sum(nil)) != p.SHA256 {
				return errAttachInvalid
			}
			isImage := p.Role == saaswire.PiThumb || slices.Contains(images, i)
			if isImage {
				kind, width, height, ok := imageHeader(f)
				edge := maxViewEdge
				if p.Role == saaswire.PiThumb {
					edge = maxThumbEdge
				}
				if !ok || kind != p.Type || width > edge || height > edge {
					return errAttachInvalid
				}
				p.Width, p.Height = width, height
			}
			if i == text {
				lines, ok := textLines(f)
				if !ok {
					return errAttachInvalid
				}
				meta.Lines = lines
			}
			return nil
		}()
		if err != nil {
			return err
		}
	}
	for i := range meta.Parts {
		if os.Rename(filepath.Join(dir, fmt.Sprintf("u%d", i)), filepath.Join(dir, meta.fileName(i))) != nil {
			return ErrState
		}
	}
	return m.saveMeta(ctx, id, meta)
}

// imageHeader reads the format and size of a PNG, JPEG or WebP.
func imageHeader(f *os.File) (mime string, width, height int, ok bool) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, 0, false
	}
	head := make([]byte, 30)
	if _, err := io.ReadFull(f, head); err == nil && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP" {
		switch string(head[12:16]) {
		case "VP8 ":
			if head[23] != 0x9d || head[24] != 0x01 || head[25] != 0x2a {
				return "", 0, 0, false
			}
			width = int(binary.LittleEndian.Uint16(head[26:])) & 0x3fff
			height = int(binary.LittleEndian.Uint16(head[28:])) & 0x3fff
		case "VP8L":
			if head[20] != 0x2f {
				return "", 0, 0, false
			}
			bits := binary.LittleEndian.Uint32(head[21:])
			width, height = int(bits&0x3fff)+1, int(bits>>14&0x3fff)+1
		case "VP8X":
			width = 1 + int(uint32(head[24])|uint32(head[25])<<8|uint32(head[26])<<16)
			height = 1 + int(uint32(head[27])|uint32(head[28])<<8|uint32(head[29])<<16)
		}
		return "image/webp", width, height, width > 0 && height > 0
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, 0, false
	}
	config, format, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil || format != "png" && format != "jpeg" || config.Width <= 0 || config.Height <= 0 {
		return "", 0, 0, false
	}
	return "image/" + format, config.Width, config.Height, true
}

// lineReader splits text at newlines and, for very long lines, every maxLine bytes.
func lineReader(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		window := data[:min(len(data), maxLine)]
		if i := strings.IndexByte(string(window), '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if len(data) >= maxLine+utf8.UTFMax || atEOF && len(data) > maxLine {
			cut := maxLine
			for cut > 0 && !utf8.RuneStart(data[cut]) {
				cut--
			}
			// A newline right at the cut ends this line, not an empty one.
			if data[cut] == '\n' {
				return cut + 1, data[:cut], nil
			}
			return cut, data[:cut], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	return sc
}

// textLines checks that a file is UTF-8 text and counts its lines.
func textLines(f *os.File) (int, bool) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, false
	}
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		c, size, err := r.ReadRune()
		if err == io.EOF {
			break
		}
		if err != nil || c == 0 || c == utf8.RuneError && size == 1 {
			return 0, false
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, false
	}
	sc, lines := lineReader(f), 0
	for sc.Scan() {
		lines++
	}
	return lines, sc.Err() == nil
}

// attachDiscard removes an upload that no conversation uses. The caller holds
// the state lock.
func (m *Manager) attachDiscard(in saaswire.PiAttachDiscard) (result, error) {
	if u := m.pendingUpload(in.AttachmentID); u != nil {
		u.mu.Lock()
		defer u.mu.Unlock()
		if !u.gone {
			m.drop(in.AttachmentID, u)
			return result{"ok": true}, nil
		}
	}
	a, err := m.attachment(in.AttachmentID)
	if errors.Is(err, errAttachMissing) {
		return result{"ok": true}, nil
	}
	if err != nil {
		return nil, err
	}
	if a.Session != "" {
		return nil, errConflict
	}
	if os.RemoveAll(a.dir) != nil {
		return nil, ErrState
	}
	return result{"ok": true}, nil
}

func (m *Manager) attachRead(in saaswire.PiAttachRead) (result, error) {
	a, err := m.attachment(in.AttachmentID)
	if err != nil {
		return nil, err
	}
	if in.Part >= len(a.Parts) || in.Index >= chunks(a.Parts[in.Part].Size) {
		return nil, errAttachInvalid
	}
	p := a.Parts[in.Part]
	f, err := openFile(a.path(in.Part))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, min(saaswire.PiChunk, p.Size-in.Index*saaswire.PiChunk))
	if _, err := f.ReadAt(data, int64(in.Index)*saaswire.PiChunk); err != nil {
		return nil, ErrState
	}
	return result{"data": data, "size": p.Size, "type": p.Type}, nil
}

// Quiet reports a command that the audit log skips: chunks of an upload, and
// downloads after the first of the same attachment.
func (m *Manager) Quiet(cmd saaswire.Command) bool {
	switch in := saaswire.ParsePi(cmd).(type) {
	case saaswire.PiAttachChunk:
		return true
	case saaswire.PiAttachRead:
		m.files.mu.Lock()
		defer m.files.mu.Unlock()
		if m.files.read[in.AttachmentID] {
			return true
		}
		if m.files.read == nil || len(m.files.read) >= 4096 {
			m.files.read = map[string]bool{}
		}
		m.files.read[in.AttachmentID] = true
	}
	return false
}

func (m *Manager) sessionFiles(session string) (sessionFiles, error) {
	var s sessionFiles
	err := m.load(sessionFilesName(session), maxThread, &s)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if s.Turns == nil {
		s.Turns = map[string]turnFiles{}
	}
	return s, err
}

// turnAttachments loads what one turn carries. A deleted upload is left out.
func (m *Manager) turnAttachments(files turnFiles) []attachment {
	var out []attachment
	for _, id := range files.Attachments {
		if a, err := m.attachment(id); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func views(files []attachment) []result {
	out := make([]result, len(files))
	for i, a := range files {
		out[i] = a.view()
	}
	return out
}

// sendable loads the uploads of a new message. session is the conversation it
// continues, empty for a new one.
func (m *Manager) sendable(ids []string, session string) ([]attachment, error) {
	var out []attachment
	images, size := 0, 0
	for _, id := range ids {
		a, err := m.attachment(id)
		if err != nil {
			return nil, err
		}
		if a.Session != "" && a.Session != session {
			return nil, errAttachMissing
		}
		for _, i := range a.imageParts() {
			images++
			size += a.Parts[i].Size
		}
		out = append(out, a)
	}
	if images > maxImages || size > maxImageBytes {
		return nil, errAttachLimit
	}
	return out, nil
}

// bind records that a turn carries these uploads, before the turn runs, so an
// interrupted turn keeps them. The caller holds the state lock.
func (m *Manager) bind(ctx context.Context, session, turnID string, files []attachment, auto bool) error {
	list, err := m.sessionFiles(session)
	if err != nil {
		return err
	}
	entry := turnFiles{Auto: auto}
	for _, a := range files {
		entry.Attachments = append(entry.Attachments, a.id)
		if a.Session == "" {
			a.Session = session
			if err := m.saveMeta(ctx, a.id, a.fileMeta); err != nil {
				return err
			}
		}
	}
	list.Turns[turnID] = entry
	return m.save(ctx, sessionFilesName(session), list, maxThread)
}

// forgetFiles removes a deleted conversation's uploads.
func (m *Manager) forgetFiles(session string) error {
	list, err := m.sessionFiles(session)
	if err != nil {
		return err
	}
	for _, turn := range list.Turns {
		for _, a := range m.turnAttachments(turn) {
			if a.Session == session && os.RemoveAll(a.dir) != nil {
				return ErrState
			}
		}
	}
	if err := os.Remove(filepath.Join(m.dir, sessionFilesName(session))); err != nil && !os.IsNotExist(err) {
		return ErrState
	}
	return nil
}

func (m *Manager) sessionExists(id string) bool {
	for _, name := range []string{chatFile(id), threadFile(id)} {
		if _, err := os.Lstat(filepath.Join(m.dir, name)); !os.IsNotExist(err) {
			return true
		}
	}
	return m.sessionBusy(id)
}

// sweep removes uploads nobody will use: half written ones from an earlier run,
// ones never sent, and ones of a conversation that is gone, which an older
// Agent leaves behind when it deletes one. It is best effort and rare. The
// caller holds the state lock.
func (m *Manager) sweep() {
	m.files.mu.Lock()
	due := time.Since(m.files.swept) >= sweepEvery
	if due {
		m.files.swept = time.Now()
	}
	m.files.mu.Unlock()
	if !due {
		return
	}
	entries, err := os.ReadDir(filepath.Join(m.dir, attachDir))
	if err != nil {
		return
	}
	// While another process runs turns, its new conversations have no file yet.
	m.mu.Lock()
	orphans := m.holders > 0
	m.mu.Unlock()
	if !orphans {
		if lock, err := m.tryTurnsLock(context.Background()); err == nil {
			defer lock.Close()
			orphans = true
		}
	}
	for _, e := range entries {
		id := e.Name()
		// Asked first: an upload that finishes meanwhile has its metadata
		// written before it stops being pending.
		if m.pendingUpload(id) != nil {
			continue
		}
		a, err := m.attachment(id)
		switch {
		case errors.Is(err, errAttachMissing):
		case err != nil:
			continue
		case a.Session == "":
			if time.Since(a.Created) < unsentTTL {
				continue
			}
		case !orphans || m.sessionExists(a.Session):
			continue
		}
		if dir, err := m.attachmentDir(id, false); err == nil {
			_ = os.RemoveAll(dir)
		}
	}
	// An abandoned upload in memory expires with the rest.
	m.files.mu.Lock()
	var stale []string
	for id, u := range m.files.uploads {
		if time.Since(u.meta.Created) >= unsentTTL {
			stale = append(stale, id)
		}
	}
	m.files.mu.Unlock()
	for _, id := range stale {
		if u := m.pendingUpload(id); u != nil {
			u.mu.Lock()
			m.drop(id, u)
			u.mu.Unlock()
		}
	}
	all, _ := os.ReadDir(m.dir)
	for _, e := range all {
		id, ok := strings.CutPrefix(e.Name(), "files-")
		if id, found := strings.CutSuffix(id, ".json"); ok && found && orphans && !m.sessionExists(id) {
			_ = os.Remove(filepath.Join(m.dir, e.Name()))
		}
	}
}
