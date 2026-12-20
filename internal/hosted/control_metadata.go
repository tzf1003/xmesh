package hosted

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tzf1003/xmesh/internal/saaswire"
	"strings"
	"unicode"
)

type deviceMetadata struct {
	Name     string   `json:"name"`
	Alias    string   `json:"alias"`
	Tags     []string `json:"tags"`
	Group    string   `json:"group"`
	Notes    string   `json:"notes"`
	Revision uint64   `json:"revision"`
}

func (v deviceMetadata) valid() bool {
	if len(v.Name) > 128 || len(v.Alias) > 96 || len(v.Group) > 96 || len(v.Notes) > 2048 || len(v.Tags) > 32 {
		return false
	}
	for _, s := range []string{v.Name, v.Alias, v.Group} {
		if strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return false
		}
	}
	for _, s := range v.Tags {
		if len(s) > 64 || !saaswire.PiTitleValid(s) {
			return false
		}
	}
	return !strings.ContainsRune(v.Notes, 0)
}
func metaKey(tenant, id string, generation, revision uint64) []byte {
	return []byte(fmt.Sprintf("device/%s/%s/%d/%d", tenant, id, generation, revision))
}
func (c *controlStore) metadata(t *tenant, r controlRequest) (record, string) {
	var in deviceMetadata
	if !saaswire.Decode(r.Data, &in) || !in.valid() {
		return nil, "invalid_request"
	}
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	g, ok := t.trust.Find(r.ID)
	if !ok || !t.reg.active(t.id, r.ID) {
		return nil, "unknown_device"
	}
	tx, err := c.db.Begin()
	if err != nil {
		return nil, "storage_unavailable"
	}
	defer tx.Rollback()
	var rev uint64
	e := tx.QueryRow(`SELECT rev FROM metadata WHERE tenant=? AND device=? AND generation=?`, t.id, r.ID, g.Generation).Scan(&rev)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, "storage_unavailable"
	}
	if rev != r.Revision {
		return nil, "revision_conflict"
	}
	in.Revision = rev + 1
	blob := c.box.Seal(nil, nil, asRaw(in), metaKey(t.id, r.ID, g.Generation, in.Revision))
	if _, e = tx.Exec(`INSERT OR REPLACE INTO metadata VALUES(?,?,?,?,?)`, t.id, r.ID, g.Generation, in.Revision, blob); e != nil || controlAudit(tx, t.id, newTraceID(), "device.metadata", r.ID, "succeeded", "") != nil || tx.Commit() != nil {
		return nil, "storage_unavailable"
	}
	return record{"item": in}, ""
}
func (c *controlStore) readMetadata(tenant string, v *deviceView) {
	var rev uint64
	var blob []byte
	if c.db.QueryRow(`SELECT rev,data FROM metadata WHERE tenant=? AND device=? AND generation=?`, tenant, v.ID, v.Generation).Scan(&rev, &blob) != nil {
		return
	}
	b, err := c.box.Open(nil, nil, blob, metaKey(tenant, v.ID, v.Generation, rev))
	var m deviceMetadata
	if err != nil || json.Unmarshal(b, &m) != nil {
		return
	}
	v.Metadata = &m
	if m.Name != "" {
		v.Name = m.Name
	}
}
