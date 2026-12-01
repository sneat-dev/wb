package worktrees

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var missingRegistrationReflogLine = regexp.MustCompile(`^([0-9a-f]+) ([0-9a-f]+) [^<>\t\n]+ <[^<>\t\n]*> [0-9]+ [+-][0-9]{4}(?:\t[^\x00\n]*)?$`)

// Quarantining a registration also removes its normal Git GC roots. Every
// retained nonzero history ID must therefore remain reachable from the same
// freshly fetched target; preserving only its textual metadata is insufficient.
func missingRegistrationHistoryHeads(snapshot missingRegistrationSnapshot, head string) ([]string, error) {
	heads := map[string]bool{head: true}
	add := func(id string, allowZero bool) error {
		if !sourceObjectID(id) || len(id) != len(head) {
			return fmt.Errorf("retained registration history has a malformed object ID")
		}
		if id == strings.Repeat("0", len(head)) {
			if allowZero {
				return nil
			}
			return fmt.Errorf("retained ORIG_HEAD is not a commit ID")
		}
		heads[id] = true
		return nil
	}
	if original, present := snapshot.files["ORIG_HEAD"]; present {
		if err := add(strings.TrimSuffix(string(original), "\n"), false); err != nil {
			return nil, err
		}
	}
	if log, present := snapshot.files["logs/HEAD"]; present {
		lines := strings.Split(string(log), "\n")
		if len(lines) < 2 || lines[len(lines)-1] != "" {
			return nil, fmt.Errorf("retained HEAD reflog is incomplete")
		}
		for _, line := range lines[:len(lines)-1] {
			match := missingRegistrationReflogLine.FindStringSubmatch(line)
			if match == nil {
				return nil, fmt.Errorf("retained HEAD reflog has an unfamiliar record")
			}
			for _, id := range match[1:3] {
				if err := add(id, true); err != nil {
					return nil, err
				}
			}
		}
	}
	result := make([]string, 0, len(heads))
	for id := range heads {
		result = append(result, id)
	}
	sort.Strings(result)
	return result, nil
}
