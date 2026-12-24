package hosted

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// The preference belongs to one enrollment. Its revision binds a browser's
// explicit choice to that device, even across a full -> ask -> full change.
type piMode struct {
	Mode     string `json:"device_mode"`
	Revision string `json:"mode_revision"`
}

func piModeKey(tenant string, key commandKey) []byte {
	return []byte(fmt.Sprintf("pi-mode/%s/%s/%d", tenant, key.device, key.generation))
}

func (c *controlStore) readPiMode(q interface{ QueryRow(string, ...any) *sql.Row }, tenant string, key commandKey) (piMode, error) {
	var data []byte
	err := q.QueryRow("SELECT data FROM pi_modes WHERE tenant=? AND device=? AND generation=?", tenant, key.device, key.generation).Scan(&data)
	aad := piModeKey(tenant, key)
	if errors.Is(err, sql.ErrNoRows) {
		// Bind the initial form to this registration without writing on a read.
		id := sha256.Sum256(aad)
		return piMode{"ask", fmt.Sprintf("%x", id[:16])}, nil
	}
	if err != nil {
		return piMode{}, err
	}
	plain, err := c.box.Open(nil, nil, data, aad)
	var mode piMode
	if err != nil || !saaswire.Decode(plain, &mode) || !saaswire.PiExecutionMode(mode.Mode) || !commandIDPattern.MatchString(mode.Revision) {
		return piMode{}, errors.New("invalid Pi mode record")
	}
	return mode, nil
}

func (c *controlStore) setPiMode(ctx context.Context, t *tenant, r controlRequest) (record, string) {
	var in piMode
	if r.Kind != "pi" || r.ID == "" || r.RequestID == "" || !saaswire.Decode(r.Data, &in) ||
		!saaswire.PiExecutionMode(in.Mode) || !commandIDPattern.MatchString(in.Revision) {
		return nil, "invalid_request"
	}
	t.piModeMu.Lock()
	defer t.piModeMu.Unlock()
	t.enrollment.Lock()
	defer t.enrollment.Unlock()
	grant, ok := t.trust.Find(r.ID)
	if !ok || !t.reg.active(t.id, r.ID) {
		return nil, "unknown_device"
	}
	key := commandKey{r.ID, grant.Generation, r.RequestID}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "storage_unavailable"
	}
	defer tx.Rollback()
	current, err := c.readPiMode(tx, t.id, key)
	if err != nil {
		return nil, "storage_unavailable"
	}
	if current.Revision != in.Revision {
		return nil, "pi_mode_changed"
	}
	if current.Mode == in.Mode {
		return record{"item": current}, ""
	}
	next := piMode{in.Mode, newTraceID()}
	data := c.box.Seal(nil, nil, asRaw(next), piModeKey(t.id, key))
	if _, err = tx.Exec("INSERT OR REPLACE INTO pi_modes VALUES(?,?,?,?)", t.id, r.ID, grant.Generation, data); err != nil ||
		controlAudit(tx, t.id, r.RequestID, "pi.mode."+next.Mode, r.ID, "succeeded", "") != nil || tx.Commit() != nil {
		return nil, "storage_unavailable"
	}
	return record{"item": next}, ""
}

// Check before sending anything to a model and again for each tool permit.
func (t *tenant) currentPiMode(key commandKey, in saaswire.PiSend) bool {
	if in.DeviceMode != "full" {
		return true
	}
	if t.control == nil {
		return false
	}
	m, err := t.control.readPiMode(t.control.db, t.id, key)
	return err == nil && m.Mode == "full" && m.Revision == in.ModeRevision
}
