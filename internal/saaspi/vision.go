package saaspi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/tzf1003/xmesh/internal/saaswire"
)

// Whether a model reads images comes from the component's own model catalog,
// reduced at build time, unless the owner says otherwise. The owner's word
// lives in its own file: older Agents decode the catalog strictly.
const (
	modelsPath = "assets/models.json.gz"
	visionName = "vision.json"

	visionYes     = "yes"
	visionNo      = "no"
	visionUnknown = "unknown"
)

type modelFacts struct {
	// Image is absent when vendors disagree about a model of this name.
	Image   *bool `json:"image,omitempty"`
	Context int   `json:"context,omitempty"`
}

var modelTable = sync.OnceValue(func() map[string]modelFacts {
	table := map[string]modelFacts{}
	data, err := assets.Open(modelsPath)
	if err != nil {
		return table // A source-only build knows no models.
	}
	defer data.Close()
	r, err := gzip.NewReader(data)
	if err != nil {
		return table
	}
	raw, err := io.ReadAll(io.LimitReader(r, 4<<20))
	if err != nil || json.Unmarshal(raw, &table) != nil {
		return map[string]modelFacts{}
	}
	return table
})

// A catalog window above this would send far more, and cost far more, than
// the owner has reason to expect.
const maxCatalogContext = 128 << 10

// contextWindow is the owner's setting, else the catalog's for a model of this
// name, else zero for the component's own default.
func contextWindow(configured int, model string) int {
	if configured > 0 {
		return configured
	}
	return min(modelTable()[modelKey(model)].Context, maxCatalogContext)
}

// modelKey is a model's name without the vendor a gateway puts before it.
func modelKey(model string) string {
	return strings.ToLower(model[strings.LastIndexByte(model, '/')+1:])
}

type visionChoices struct {
	Profiles map[string]map[string]bool `json:"profiles"`
}

// visionChoices is best effort: an unreadable file leaves the catalog's answer.
func (m *Manager) visionChoices() visionChoices {
	var v visionChoices
	if err := m.load(visionName, maxState, &v); err != nil && !errors.Is(err, os.ErrNotExist) {
		v = visionChoices{}
	}
	return v
}

func (v visionChoices) of(profile, model string) string {
	image, ok := v.Profiles[profile][model]
	if !ok {
		facts := modelTable()[modelKey(model)]
		if facts.Image == nil {
			return visionUnknown
		}
		image = *facts.Image
	}
	if image {
		return visionYes
	}
	return visionNo
}

func (m *Manager) setVision(ctx context.Context, c *catalog, in saaswire.PiVision) (result, error) {
	p, ok := c.Profiles[in.ProfileID]
	if !ok || !slices.Contains(p.Models, in.Model) {
		return nil, ErrInvalid
	}
	v := m.visionChoices()
	if v.Profiles == nil {
		v.Profiles = map[string]map[string]bool{}
	}
	// Choices of removed profiles go at the next change.
	for id := range v.Profiles {
		if _, ok := c.Profiles[id]; !ok {
			delete(v.Profiles, id)
		}
	}
	if in.Vision == nil {
		delete(v.Profiles[in.ProfileID], in.Model)
	} else {
		if v.Profiles[in.ProfileID] == nil {
			v.Profiles[in.ProfileID] = map[string]bool{}
		}
		v.Profiles[in.ProfileID][in.Model] = *in.Vision
	}
	if err := m.save(ctx, visionName, v, maxState); err != nil {
		return nil, err
	}
	return result{"ok": true, "vision": v.of(in.ProfileID, in.Model)}, nil
}

// profileOut adds what the console needs to know to a stored assignment.
type profileOut struct {
	profileView
	Vision map[string]string `json:"vision"`
}

func (m *Manager) listProfiles(c *catalog) []profileOut {
	choices := m.visionChoices()
	views := c.list()["profiles"].([]profileView)
	out := make([]profileOut, len(views))
	for i, v := range views {
		out[i] = profileOut{v, map[string]string{}}
		for _, model := range v.Models {
			out[i].Vision[model] = choices.of(v.ID, model)
		}
	}
	return out
}
