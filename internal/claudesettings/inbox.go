package claudesettings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// MergeInbox preserves unrelated settings and hooks in both harnesses. Decode
// numbers losslessly and reject unexpected shapes instead of resetting them.
func MergeInbox(path, command string) ([]byte, bool, error) {
	settings := map[string]any{}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	if len(bytes.TrimSpace(raw)) != 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if !json.Valid(raw) || dec.Decode(&settings) != nil || settings == nil {
			return nil, false, fmt.Errorf("invalid settings object in %s", path)
		}
	}
	hooks, ok := settings["hooks"].(map[string]any)
	if _, exists := settings["hooks"]; exists && !ok {
		return nil, false, fmt.Errorf("invalid hooks object in %s", path)
	}
	if !ok {
		hooks = map[string]any{}
		settings["hooks"] = hooks
	}
	changed := false
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PostToolUse"} {
		entries, ok := hooks[event].([]any)
		if _, exists := hooks[event]; exists && !ok {
			return nil, false, fmt.Errorf("invalid %s hooks in %s", event, path)
		}
		present := false
		for _, entry := range entries {
			if EntryPresent(entry, command) && entry.(map[string]any)["matcher"] == nil {
				present = true
				break
			}
		}
		if present {
			continue
		}
		handler := map[string]any{"type": "command", "command": command, "timeout": 3}
		hooks[event] = append(entries, map[string]any{"hooks": []any{handler}})
		changed = true
	}
	data, err := Encode(settings)
	return data, changed, err
}
