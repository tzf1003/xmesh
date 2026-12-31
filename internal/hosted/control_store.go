package hosted

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tzf1003/xmesh/internal/saaswire"
	_ "modernc.org/sqlite"
)

type controlStore struct {
	release      string
	githubAPI    string
	githubClient *http.Client
	db           *sql.DB
	box          cipher.AEAD
	wg           sync.WaitGroup
	wake         chan struct{}
}

const controlSchema = `
PRAGMA secure_delete=ON;
CREATE TABLE IF NOT EXISTS metadata(tenant TEXT,device TEXT,generation INTEGER,rev INTEGER,data BLOB,PRIMARY KEY(tenant,device));
CREATE TABLE IF NOT EXISTS pi_modes(tenant TEXT,device TEXT,generation INTEGER,data BLOB NOT NULL,PRIMARY KEY(tenant,device,generation));
CREATE TABLE IF NOT EXISTS pi_calls(tenant TEXT,id TEXT,at INTEGER,PRIMARY KEY(tenant,id));
CREATE TABLE IF NOT EXISTS commands(tenant TEXT,device TEXT,generation INTEGER,id TEXT,digest BLOB,answer BLOB,PRIMARY KEY(tenant,device,generation,id));
CREATE TABLE IF NOT EXISTS receipts(tenant TEXT,key TEXT,digest BLOB,answer BLOB,PRIMARY KEY(tenant,key));
CREATE TABLE IF NOT EXISTS verifier(data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS catalog(tenant TEXT,kind TEXT,id TEXT,rev INTEGER,data BLOB NOT NULL, PRIMARY KEY(tenant,kind,id,rev));
CREATE TABLE IF NOT EXISTS jobs(tenant TEXT,id TEXT,device TEXT,generation INTEGER,kind TEXT,ref TEXT,rev INTEGER,name TEXT,action TEXT,state TEXT,error TEXT DEFAULT '',payload BLOB,updated TEXT,created INTEGER,receipt BLOB,binding TEXT,check_after INTEGER DEFAULT 0,attempt_id TEXT,runner_name TEXT,released INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(tenant,id));
CREATE INDEX IF NOT EXISTS work ON jobs(state,tenant,device,created);
CREATE INDEX IF NOT EXISTS takeovers ON jobs(tenant,device,generation,binding) WHERE action='ci.takeover';
CREATE TABLE IF NOT EXISTS events(tenant TEXT,id TEXT,action TEXT,device TEXT,state TEXT,error TEXT,updated TEXT);
CREATE INDEX IF NOT EXISTS timeline ON events(tenant,updated);
UPDATE jobs SET state='unknown',error='result_unknown' WHERE state='running';` + ciFleetSchema + historySchema

// A deployment may mount a 32-byte key independently of its volume. Once a
// database exists we must never silently generate a replacement key.
func openControl(dir string) (*controlStore, error) {
	file := filepath.Join(dir, "control.sqlite3")
	keyFile := os.Getenv("XMESH_CONTROL_KEY_FILE")
	external := keyFile != ""
	if !external {
		keyFile = filepath.Join(dir, "control.key")
	}
	key, e := os.ReadFile(keyFile)
	if !external && errors.Is(e, os.ErrNotExist) {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("control key required")
		}
		key = make([]byte, 32)
		rand.Read(key)
		f, err := os.OpenFile(keyFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, e = f.Write(key)
		if e == nil {
			e = f.Sync()
		}
		if err = f.Close(); err != nil {
			return nil, err
		}
	}
	if e != nil || len(key) != 32 {
		return nil, errors.New("invalid control key file")
	}
	block, err := aes.NewCipher(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", file)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	c := &controlStore{db: db, box: box, wake: make(chan struct{}, 1), githubAPI: "https://api.github.com", githubClient: &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(controlSchema); err != nil {
		return nil, err
	}
	// Existing jobs keep their original command ID until an explicit retry.
	for _, col := range []struct{ name, typ string }{
		{"phase", "TEXT NOT NULL DEFAULT ''"}, {"percent", "INTEGER NOT NULL DEFAULT 0"},
		{"from_version", "TEXT NOT NULL DEFAULT ''"}, {"from_start", "TEXT NOT NULL DEFAULT ''"},
		{"guarded", "INTEGER NOT NULL DEFAULT 0"}, {"verify_until", "INTEGER NOT NULL DEFAULT 0"},
		{"attempt_id", "TEXT"}, {"runner_name", "TEXT"}, {"released", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var exists bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('jobs') WHERE name=?)`, col.name).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			if _, err = tx.Exec("ALTER TABLE jobs ADD COLUMN " + col.name + " " + col.typ); err != nil {
				return nil, err
			}
		}
	}
	// A previous version could queue the same runner under several sources.
	// Keep only the latest eligible request. Interrupted writes above are
	// already unknown and must be resolved by readback.
	if _, err = tx.Exec(`UPDATE jobs AS j SET state='cancelled',error='superseded',payload=NULL,updated=?
		WHERE j.action='ci.takeover' AND j.state='queued' AND NOT (`+currentTakeover+`)`, stamp()); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS update_history ON jobs(tenant,device) WHERE kind='update';
        CREATE INDEX IF NOT EXISTS update_batch ON jobs(tenant,ref,state) WHERE kind='update';
        CREATE UNIQUE INDEX IF NOT EXISTS one_update_per_device ON jobs(tenant,device,generation)
        WHERE kind='update' AND state IN ('queued','running','unknown');
        UPDATE jobs SET state='queued',error='',phase='waiting' WHERE kind='update' AND state='unknown' AND phase='checking';
        UPDATE jobs SET phase='reconnecting',check_after=0 WHERE kind='update' AND state='unknown'`); err != nil {
		return nil, err
	}
	var check []byte
	err = tx.QueryRow("SELECT data FROM verifier").Scan(&check)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.Exec("INSERT INTO verifier VALUES(?)", box.Seal(nil, nil, nil, []byte("xmesh.control.v1")))
	} else if err == nil {
		_, err = box.Open(nil, nil, check, []byte("xmesh.control.v1"))
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if err = os.Chmod(file, 0600); err != nil {
		return nil, err
	}
	ok = true
	return c, nil
}
func (c *controlStore) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

type controlRequest struct {
	Takeover  bool            `json:"takeover"`
	Op        string          `json:"op"`
	Kind      string          `json:"kind"`
	ID        string          `json:"id"`
	Revision  uint64          `json:"revision"`
	Data      json.RawMessage `json:"data"`
	Devices   []string        `json:"devices"`
	Input     json.RawMessage `json:"input"`
	RequestID string          `json:"request_id"`
}
type record map[string]any

func stamp() string               { return time.Now().UTC().Format(time.RFC3339Nano) }
func asRaw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
func refKey(tenant, kind, id string, rev uint64) []byte {
	return []byte(fmt.Sprintf("catalog/%s/%s/%s/%d", tenant, kind, id, rev))
}
func publicRecord(data record) record {
	out := record{}
	for k, v := range data {
		if k != "secret" {
			out[k] = v
		}
	}
	out["has_secret"] = data["secret"] != nil && data["secret"] != ""
	return out
}
func (c *controlStore) openItem(tenant, kind, id string, rev uint64, b []byte) (record, error) {
	raw, err := c.box.Open(nil, nil, b, refKey(tenant, kind, id, rev))
	if err != nil {
		return nil, err
	}
	var data record
	err = json.Unmarshal(raw, &data)
	return data, err
}
func (c *controlStore) catalog(tx *sql.Tx, tenant string, r controlRequest) ([]record, error) {
	q := `SELECT id,rev,data FROM catalog a WHERE tenant=? AND kind=? AND rev=(SELECT MAX(rev) FROM catalog WHERE tenant=a.tenant AND kind=a.kind AND id=a.id) ORDER BY rowid DESC`
	args := []any{tenant, r.Kind}
	if r.Op == "versions" {
		q = `SELECT id,rev,data FROM catalog WHERE tenant=? AND kind=? AND id=? ORDER BY rev DESC`
		args = append(args, r.ID)
	}
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []record{}
	for rows.Next() {
		var id string
		var rev uint64
		var b []byte
		if err = rows.Scan(&id, &rev, &b); err != nil {
			return nil, err
		}
		data, err := c.openItem(tenant, r.Kind, id, rev, b)
		if err != nil {
			return nil, err
		}
		items = append(items, publicRecord(data))
	}
	return items, rows.Err()
}
func controlAudit(tx *sql.Tx, tenant, id, action, device, state, code string) error {
	_, e := tx.Exec("INSERT INTO events VALUES(?,?,?,?,?,?,?)", tenant, id, action, device, state, code, stamp())
	return e
}
func (c *controlStore) audit(tenant, id, action, device, state, code string) {
	_, _ = c.db.Exec("INSERT INTO events VALUES(?,?,?,?,?,?,?)", tenant, id, action, device, state, code, stamp())
}
func (c *controlStore) handle(t *tenant, w http.ResponseWriter, r *http.Request) {
	var req controlRequest
	if !readAgentBody(r, &req) {
		reject(w, 400, "invalid_request")
		return
	}
	switch r.URL.Path {
	case "/v1/pi/profiles", "/v1/pi/deployments":
		req.Kind = "pi"
	case "/v1/ci/sources", "/v1/ci/bindings":
		req.Kind = "ci"
	case "/v1/tasks":
		if req.Op == "" {
			req.Op = "tasks"
		}
	}
	if req.Kind == "ci" && (req.Op == "test" || req.Op == "targets" || req.Op == "validate" || req.Op == "takeover_check") {
		c.probeCI(t, w, r, req)
		return
	}
	out, code := c.execute(r.Context(), t, req)
	if code != "" {
		status := 409
		if code == "invalid_request" {
			status = 400
		}
		if code == "storage_unavailable" {
			status = 503
		}
		reject(w, status, code)
		return
	}
	respond(w, 200, out)
}
func (c *controlStore) execute(ctx context.Context, t *tenant, r controlRequest) (record, string) {
	const bad = "invalid_request"
	const fail = "storage_unavailable"
	if len(r.ID) > 128 || r.Revision >= 1<<53 || r.RequestID != "" && !commandIDPattern.MatchString(r.RequestID) {
		return nil, bad
	}
	if r.Op == "metadata" {
		return c.metadata(t, r)
	}
	if r.Op == "pi_mode" {
		return c.setPiMode(ctx, t, r)
	}
	if r.Op == "projects" || r.Op == "forget" {
		if r.Kind != "ci" {
			return nil, bad
		}
		return c.ciRoster(ctx, t, r)
	}
	// Snapshot the grant before acquiring the single SQLite writer. Queued work
	// is always checked against this generation again on dispatch.
	generations := map[string]uint64{}
	online := map[string]bool{}
	if r.Op == "deploy" || r.Op == "revoke" {
		if len(r.Devices) < 1 || len(r.Devices) > 256 {
			return nil, bad
		}
		for _, id := range r.Devices {
			if _, ok := generations[id]; ok {
				return nil, bad
			}
			g, ok := t.trust.Find(id)
			if !ok || !t.reg.active(t.id, id) || !t.inPlan(id) {
				return nil, "unknown_device"
			}
			generations[id] = g.Generation
			if r.Kind == "update" {
				t.enrollment.Lock()
				ch := t.agents[id]
				online[id] = ch != nil && ch.generation == g.Generation && ch.mux != nil && ch.ctx.Err() == nil
				t.enrollment.Unlock()
			}
		}
	}
	tx, e := c.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, fail
	}
	defer tx.Rollback()
	track := r.RequestID != "" && (r.Op == "deploy" || r.Op == "revoke" || r.Op == "retry")
	digest := sha256.Sum256(asRaw(r))
	if track {
		var prior, answer []byte
		err := tx.QueryRow("SELECT digest,answer FROM receipts WHERE tenant=? AND key=?", t.id, r.RequestID).Scan(&prior, &answer)
		if err == nil {
			if !bytes.Equal(prior, digest[:]) {
				return nil, "request_id_conflict"
			}
			var result record
			if json.Unmarshal(answer, &result) != nil {
				return nil, fail
			}
			return result, ""
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fail
		}
	}
	commit := func(out record) (record, string) {
		if track {
			if _, err := tx.Exec("INSERT INTO receipts VALUES(?,?,?,?)", t.id, r.RequestID, digest[:], asRaw(out)); err != nil {
				return nil, fail
			}
		}
		if tx.Commit() != nil {
			return nil, fail
		}
		c.notify()
		return out, ""
	}
	switch r.Op {
	case "updates":
		items, err := records(tx, t.id, r)
		if err != nil {
			return nil, fail
		}
		return record{"items": items, "release": c.release}, ""
	case "tasks", "audit":
		items, err := records(tx, t.id, r)
		if err != nil {
			return nil, fail
		}
		for _, item := range items {
			if item["kind"] == "update" && item["name"] != c.release {
				item["can_retry"] = false
			}
		}
		return record{"items": items}, ""
	case "deploy":
		if r.Kind == "update" {
			items, code := c.queueUpdates(tx, t.id, r, generations, online)
			if code != "" {
				return nil, code
			}
			return commit(record{"items": items, "release": c.release})
		}
	case "cancel", "retry":
		var kind string
		if e := tx.QueryRow("SELECT kind FROM jobs WHERE tenant=? AND id=?", t.id, r.ID).Scan(&kind); e == nil && kind == "update" {
			if code := c.changeUpdate(tx, t.id, r); code != "" {
				return nil, code
			}
			return commit(record{"item": record{"id": r.ID, "state": map[string]string{"retry": "queued", "cancel": "cancelled"}[r.Op]}})
		}
		state, from := "cancelled", "queued"
		var attemptID any
		if r.Op == "retry" {
			state, from = "queued", "failed"
			attemptID = newTraceID()
		}
		result, err := tx.Exec(`UPDATE jobs AS j SET state=?,updated=?,error='',attempt_id=COALESCE(?,attempt_id),
			payload=CASE WHEN state='queued' THEN NULL ELSE payload END
			WHERE tenant=? AND id=? AND state=? AND payload IS NOT NULL
			AND NOT (action='pi.remove' AND state='queued')
			AND NOT EXISTS(SELECT 1 FROM jobs newer WHERE newer.tenant=j.tenant
				AND newer.device=j.device AND newer.kind=j.kind AND (newer.ref=j.ref OR j.kind='template')
				AND newer.rowid>j.rowid AND j.kind!='ci')
			AND (action!='ci.install' OR error NOT IN ('ci_failed','result_unknown'))
			AND (action!='ci.takeover' OR state='queued' OR (`+retryTakeover+`))`,
			state, stamp(), attemptID, t.id, r.ID, from)
		if err != nil {
			return nil, fail
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			return nil, "task_conflict"
		}
		if controlAudit(tx, t.id, r.ID, r.Op, "", state, "") != nil {
			return nil, fail
		}
		return commit(record{"item": record{"id": r.ID, "state": state}})
	}
	if r.Kind != "pi" && r.Kind != "ci" && r.Kind != "template" {
		return nil, bad
	}
	if r.Op == "list" || r.Op == "versions" {
		items, err := c.catalog(tx, t.id, r)
		if err != nil {
			return nil, fail
		}
		return record{"items": items}, ""
	}
	var old record
	var rev uint64
	if r.ID == "" {
		if r.Op != "save" || r.Revision != 0 {
			return nil, bad
		}
		r.ID = newTraceID()
	} else {
		var blob []byte
		e = tx.QueryRow(`SELECT rev,data FROM catalog WHERE tenant=? AND kind=? AND id=? ORDER BY rev DESC LIMIT 1`, t.id, r.Kind, r.ID).Scan(&rev, &blob)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, "not_found"
		}
		if e != nil {
			return nil, fail
		}
		if rev != r.Revision {
			return nil, "revision_conflict"
		}
		old, e = c.openItem(t.id, r.Kind, r.ID, rev, blob)
		if e != nil {
			return nil, fail
		}
	}
	if r.Op == "deploy" || r.Op == "revoke" {
		items, code := c.queue(tx, t.id, r, old, generations)
		if code != "" {
			return nil, code
		}
		return commit(record{"items": items})
	}
	if r.Op != "save" && r.Op != "delete" {
		return nil, bad
	}
	if controlAudit(tx, t.id, r.ID, r.Kind+"."+r.Op, "", "succeeded", "") != nil {
		return nil, fail
	}
	if r.Op == "delete" {
		var active int
		if tx.QueryRow(`SELECT count(*) FROM jobs j WHERE tenant=? AND ref=? AND (state IN ('running','unknown') OR (kind='ci' AND state='succeeded' AND binding IS NOT NULL AND released=0))`, t.id, r.ID).Scan(&active) != nil {
			return nil, fail
		}
		if active > 0 {
			return nil, "in_use"
		}
		if r.Kind == "pi" {
			if code := c.syncPi(tx, t.id, r, old, true); code != "" {
				return nil, code
			}
		}
		if _, e = tx.Exec("DELETE FROM catalog WHERE tenant=? AND kind=? AND id=?", t.id, r.Kind, r.ID); e != nil {
			return nil, fail
		}
		if _, e = tx.Exec(`UPDATE jobs SET payload=NULL,state=CASE WHEN state='queued' THEN 'cancelled' ELSE state END WHERE tenant=? AND ref=? AND action!='pi.remove'`, t.id, r.ID); e != nil {
			return nil, fail
		}
		return commit(record{"item": record{"id": r.ID}})
	}
	var data record
	if !saaswire.Decode(r.Data, &data) || data == nil {
		return nil, bad
	}
	delete(data, "has_secret")
	name, _ := data["name"].(string)
	if strings.TrimSpace(name) == "" || len(name) > 128 || strings.ContainsAny(name, "\r\n\x00") {
		return nil, bad
	}
	rev++
	data["id"] = r.ID
	data["revision"] = rev
	_, provided := data["secret"]
	if provided {
		if value, ok := data["secret"].(string); !ok || value == "" && old["secret"] != nil && old["secret"] != "" {
			return nil, bad
		}
	}
	if !provided && old["secret"] != nil {
		// A retained credential cannot be redirected to a different destination.
		if data["base_url"] != old["base_url"] || data["provider"] != old["provider"] || data["auth_type"] != old["auth_type"] || data["protocol"] != old["protocol"] {
			return nil, "credential_required"
		}
		data["secret"] = old["secret"]
	}
	switch r.Kind {
	case "pi":
		var profile saaswire.PiProfile
		if !saaswire.Decode(asRaw(data), &profile) || !profile.Valid() {
			return nil, bad
		}
	case "ci":
		var src saaswire.CISource
		if !saaswire.Decode(asRaw(data), &src) || !src.Valid() || src.Secret == "" {
			return nil, bad
		}
	case "template":
		var tmp struct {
			ID       string          `json:"id"`
			Revision uint64          `json:"revision"`
			Name     string          `json:"name"`
			Config   saaswire.Config `json:"config"`
		}
		if !saaswire.Decode(asRaw(data), &tmp) {
			return nil, bad
		}
		tmp.Config.Revision = 1
		if !tmp.Config.Valid() {
			return nil, bad
		}
		data["config"] = tmp.Config
	}
	if rev > 1 && r.Kind != "template" {
		if _, e = tx.Exec(`DELETE FROM catalog WHERE tenant=? AND kind=? AND id=?`, t.id, r.Kind, r.ID); e != nil {
			return nil, fail
		}
	}
	sealed := c.box.Seal(nil, nil, asRaw(data), refKey(t.id, r.Kind, r.ID, rev))
	if _, e = tx.Exec(`INSERT INTO catalog VALUES(?,?,?,?,?)`, t.id, r.Kind, r.ID, rev, sealed); e != nil {
		return nil, fail
	}
	if rev > 1 && r.Kind != "template" {
		// Superseded credentials must never be delivered from an old retry.
		if _, e = tx.Exec(`UPDATE jobs SET payload=NULL,error='superseded',state='cancelled',updated=? WHERE tenant=? AND ref=? AND (state='failed' OR (kind='ci' AND state='queued')) AND action!='pi.remove'`, stamp(), t.id, r.ID); e != nil {
			return nil, fail
		}
	}
	if rev > 1 && r.Kind == "pi" {
		r.Revision = rev
		if code := c.syncPi(tx, t.id, r, data, false); code != "" {
			return nil, code
		}
	}
	return commit(record{"item": publicRecord(data)})
}

func usableSource(data record) bool {
	if data["disabled"] == true {
		return false
	}
	if v, ok := data["expires_at"].(string); ok && v != "" {
		until, err := time.Parse(time.RFC3339, v)
		return err == nil && time.Now().Before(until)
	}
	return true
}

func (c *controlStore) probeCI(t *tenant, w http.ResponseWriter, r *http.Request, req controlRequest) {
	if len(req.Devices) != 1 || req.ID == "" || req.Revision == 0 || req.Revision >= 1<<53 {
		reject(w, 400, "invalid_request")
		return
	}
	id := req.Devices[0]
	cmd := saaswire.Command{ID: newTraceID(), Action: "ci." + req.Op}
	key, ok := t.authorizeCommand(w, r, id, cmd.ID, cmd.Action)
	if !ok {
		return
	}
	var blob []byte
	if c.db.QueryRowContext(r.Context(), "SELECT data FROM catalog WHERE tenant=? AND kind='ci' AND id=? AND rev=?", t.id, req.ID, req.Revision).Scan(&blob) != nil {
		reject(w, 409, "revision_conflict")
		return
	}
	source, err := c.openItem(t.id, "ci", req.ID, req.Revision, blob)
	if err != nil {
		reject(w, 503, "storage_unavailable")
		return
	}
	if !usableSource(source) {
		reject(w, 409, "source_unavailable")
		return
	}
	opts := record{}
	if req.Op == "takeover_check" {
		// Only the Agent can resolve a binding to a repository and runner ID.
		var p struct {
			ID string `json:"id"`
		}
		if !saaswire.Decode(req.Input, &p) || p.ID == "" {
			reject(w, 400, "invalid_request")
			return
		}
		opts["id"] = p.ID
	}
	if req.Op == "validate" {
		if !saaswire.Decode(req.Input, &opts) || opts == nil || opts["source"] != nil {
			reject(w, 400, "invalid_request")
			return
		}
		opts["id"] = cmd.ID
	}
	opts["source"] = source
	cmd.Input = asRaw(opts)
	input := cmd.Parse()
	if input == nil {
		reject(w, 400, "invalid_request")
		return
	}
	ch, prev := t.beginCommand(key, false, cmd.Action, input)
	if ch == nil {
		prev.respond(w)
		return
	}
	defer ch.release()
	if ch.mux == nil {
		reject(w, 409, "upgrade_required")
		return
	}
	reply := t.exchange(r.Context(), id, ch, cmd)
	v := t.finishCommand(key, false, ch, reply)
	if v.Error == "" {
		if secret, _ := source["secret"].(string); secret != "" && bytes.Contains(v.Result, []byte(secret)) {
			v.Error = "ci_failed"
		} else if req.Op == "takeover_check" {
			var check struct {
				OK bool `json:"ok"`
			}
			if !saaswire.Decode(v.Result, &check) || !check.OK {
				v.Error = "ci_failed"
			} else {
				v.Result = asRaw(check)
			}
		}
	}
	c.audit(t.id, cmd.ID, cmd.Action, id, v.State, v.Error)
	if v.Error != "" {
		v.respond(w)
		return
	}
	respond(w, 200, record{"item": v.Result})
}
