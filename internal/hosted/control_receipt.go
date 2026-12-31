package hosted

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Reserve before sending a mutation. A server crash leaves an unknown outcome,
// never permission to send the same mutation twice. Chat bodies and replies
// live exclusively on the device and are excluded from these receipts.
func durableAction(action string) bool {
	switch action {
	case "service.startup", "service.restart", "service.reload", "service.relaunch", "update.apply", "config.apply", "config.rollback", "ci.bind", "ci.unbind", "ci.remove", "ci.restart", "ci.repair", "ci.upgrade", "ci.pause", "ci.resume", "ci.drain", "pi.send", "pi.start", "pi.chat", "pi.delete", "pi.rename", "pi.reset", "pi.configure", "connector.enable", "connector.disable", "connector.reauthorize":
		return true
	}
	return false
}
func receiptKey(tenant string, k commandKey) []byte {
	return []byte(fmt.Sprintf("command/%s/%s/%d/%s", tenant, k.device, k.generation, k.id))
}
func (c *controlStore) previousCommand(tenant string, k commandKey, fingerprint []byte) (commandOutcome, bool) {
	var digest, blob []byte
	err := c.db.QueryRow(`SELECT digest,answer FROM commands WHERE tenant=? AND device=? AND generation=? AND id=?`, tenant, k.device, k.generation, k.id).Scan(&digest, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return commandOutcome{}, false
	}
	if err != nil {
		return commandOutcome{Error: "storage_unavailable"}, true
	}
	if fingerprint != nil && !bytes.Equal(digest, fingerprint) {
		return commandOutcome{Error: "request_id_conflict"}, true
	}
	if len(blob) > 0 {
		raw, e := c.box.Open(nil, nil, blob, receiptKey(tenant, k))
		var v commandOutcome
		if e == nil && json.Unmarshal(raw, &v) == nil {
			return v, true
		}
	}
	return commandOutcome{State: "unknown"}, true
}
func (c *controlStore) reserveCommand(tenant string, k commandKey, fingerprint [sha256.Size]byte) (commandOutcome, bool) {
	if v, found := c.previousCommand(tenant, k, fingerprint[:]); found {
		return v, true
	}
	_, err := c.db.Exec(`INSERT INTO commands(tenant,device,generation,id,digest) VALUES(?,?,?,?,?)`, tenant, k.device, k.generation, k.id, fingerprint[:])
	if err != nil {
		return commandOutcome{Error: "storage_unavailable"}, true
	}
	return commandOutcome{}, false
}
func (c *controlStore) completeCommand(tenant string, k commandKey, action string, v commandOutcome) {
	if strings.HasPrefix(action, "pi.") || strings.HasPrefix(action, "connector.") || strings.HasPrefix(action, "ci.") {
		if v.State == "complete" && v.Error == "" {
			v.Result = asRaw(record{"ok": true})
		}
	}
	sealed := c.box.Seal(nil, nil, asRaw(v), receiptKey(tenant, k))
	_, _ = c.db.Exec(`UPDATE commands SET answer=? WHERE tenant=? AND device=? AND generation=? AND id=?`, sealed, tenant, k.device, k.generation, k.id)
}

// Only use before submitting to the device, with enrollment locked.
func (t *tenant) abandonCommandLocked(k commandKey) {
	if t.control != nil && durableAction(t.results[k].action) {
		_, _ = t.control.db.Exec(`DELETE FROM commands WHERE tenant=? AND device=? AND generation=? AND id=? AND answer IS NULL`, t.id, k.device, k.generation, k.id)
	}
	delete(t.results, k)
}
