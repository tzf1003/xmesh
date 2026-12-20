package saasci

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

var managerID = regexp.MustCompile(`^r_[a-zA-Z0-9]{12}$`)

// Each manager gets its own random identity, even for a shared runner token on
// a machine with another GitLab installation. Keep a copy outside the mount.
func (i *instance) initManager(dir string) error {
	id := "r_" + rand.Text()[:12]
	if err := os.WriteFile(filepath.Join(dir, ".runner_system_id"), []byte(id), 0600); err != nil {
		return errState
	}
	i.ManagerIDs = append(i.ManagerIDs, id)
	return nil
}
func (i *instance) validManagers() bool {
	if i.Request.Source.Provider != "gitlab" {
		return len(i.ManagerIDs) == 0
	}
	if len(i.ManagerIDs) != i.Request.Concurrency {
		return false
	}
	for _, id := range i.ManagerIDs {
		if !managerID.MatchString(id) {
			return false
		}
	}
	return true
}
func (f *fleet) detachManager(ctx context.Context, i *instance, n int) error {
	dir := i.slot(n)
	path := filepath.Join(dir, "config.toml")
	identity := filepath.Join(dir, ".runner_system_id")
	if !realDir(i.dir) || !realDir(dir) || !regular(path, 1<<20) || !regular(identity, 64) {
		return errState
	}
	id, err := os.ReadFile(identity)
	if err != nil || strings.TrimSpace(string(id)) != i.ManagerIDs[n] {
		return ErrNotAllowed
	}
	var config struct {
		Runners []struct {
			URL   string `toml:"url"`
			Token string `toml:"token"`
		} `toml:"runners"`
	}
	data, err := os.ReadFile(path)
	if err != nil || toml.Unmarshal(data, &config) != nil || len(config.Runners) != 1 {
		return errState
	}
	r := config.Runners[0]
	s := i.Request.Source
	if r.Token == "" || len(r.Token) > 8192 || strings.TrimRight(r.URL, "/") != strings.TrimRight(s.BaseURL, "/") {
		return ErrNotAllowed
	}
	// The coordinator's manager endpoint leaves all other managers and the
	// shared runner intact. Never fall back to the runner deletion endpoint.
	body, _ := json.Marshal(map[string]string{"token": r.Token, "system_id": i.ManagerIDs[n]})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, apiBase(s)+"/runners/managers", bytes.NewReader(body))
	if err != nil {
		return errState
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return ErrNotAllowed
	}
	return nil
}
