package saaspi

import (
	"context"
	"encoding/json"
	"slices"
)

// show_file puts a file of the device into the conversation as a card the owner
// can preview and download. It only looks the file up, so it needs and is
// admitted as fs_stat; the content travels later over the owner's own
// workspace connection.
const (
	showName = "show_file"
	statName = "fs_stat"
)

// grantName is the device tool whose permission a Pi tool uses.
func grantName(name string) string {
	if name == showName {
		return statName
	}
	return name
}

// WithShowFile offers show_file on a device-owned turn that may look files up.
func WithShowFile(d *DeviceTools) {
	if !slices.ContainsFunc(d.Specs, func(s ToolSpec) bool { return s.Name == statName }) {
		return
	}
	str := map[string]any{"type": "string"}
	d.Specs = append(d.Specs, ToolSpec{
		Name: showName,
		Description: "Show a file on this device to the user in the conversation, as a card they can preview and download. " +
			"Use it after creating a file the user asked for, or when they want to see one. It does not return the content.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": str, "cwd": str},
			"required": []string{"path"}, "additionalProperties": false},
	})
	call := d.Call
	d.Call = func(ctx context.Context, name string, args json.RawMessage) (any, bool) {
		if name != showName {
			return call(ctx, name, args)
		}
		out, failed := call(ctx, statName, args)
		if failed {
			return out, true
		}
		info, ok := readStat(out)
		// fs_stat describes a link itself; the card is about what it leads to.
		if ok && info.Exists && info.Type == "symlink" {
			again, err := json.Marshal(map[string]string{"path": info.Path})
			if err != nil {
				return map[string]string{"error": "device_unavailable"}, true
			}
			if out, failed = call(ctx, statName, again); failed {
				return out, true
			}
			info, ok = readStat(out)
		}
		switch {
		case !ok:
			return map[string]string{"error": "device_unavailable"}, true
		case !info.Exists:
			return map[string]string{"error": "not_found"}, true
		case info.Type == "dir":
			return map[string]string{"error": "is_a_directory"}, true
		}
		return map[string]any{"path": info.Path, "size": info.Size, "shown": true}, false
	}
}

type statInfo struct {
	Path   string `json:"resolved_path"`
	Exists bool   `json:"exists"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
}

// readStat reads the result of fs_stat as the device's tools return it.
func readStat(out any) (info statInfo, ok bool) {
	data, err := json.Marshal(out)
	return info, err == nil && json.Unmarshal(data, &info) == nil && info.Path != ""
}
