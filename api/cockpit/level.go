package cockpit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// withheldAtRepositories is the one definition of what the `repositories`
// detail level withholds from an envelope: the daemon's reduction is tested
// against it and Cockpit refuses a snapshot that carries any of it
// (cockpit-connect#req:detail-level-applied-on-the-machine). A path is dotted,
// and `[]` marks each element of an array.
var withheldAtRepositories = []string{
	"fleet.worktrees[].name",
	"fleet.worktrees[].task",
	"fleet.worktrees[].stream",
	"fleet.worktrees[].branch",
	"fleet.pull_requests[].worktree",
	"fleet.pull_requests[].branch",
	"fleet.pull_requests[].failed_check",
	"fleet.pull_requests[].title",
	"fleet.agents[].task",
	"fleet.agents[].worktrees",
	"fleet.throughput.slowest[].task",
}

// worktreeBranch is the one withheld path with an exception: a worktree on
// its repository's default branch may name it, since the repository already
// does.
const worktreeBranch = "fleet.worktrees[].branch"

// WithheldAtRepositories returns the envelope paths the `repositories` level
// withholds, in a stable order.
func WithheldAtRepositories() []string {
	return append([]string(nil), withheldAtRepositories...)
}

// CheckLevel reports whether envelope carries anything above level. At `full`
// every envelope passes; at `repositories` one that carries a withheld path
// with a value, or a value of the wrong JSON type where a withheld path
// leads, is refused. At every level an object with a duplicate key is
// refused, and at `repositories` so is a key that differs only in case from
// a name on a withheld path: a case-insensitive decoder such as Go's would
// otherwise read what this check did not. The error names the path, never
// the value.
func CheckLevel(envelope json.RawMessage, level Level) error {
	decoder := json.NewDecoder(bytes.NewReader(envelope))
	decoder.UseNumber()
	parsed, err := (&strictReader{decoder: decoder, foldCase: level == LevelRepositories}).value("", 0)
	if err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return invalid("envelope")
	}
	root, _ := parsed.(map[string]any)
	if root == nil {
		return invalid("envelope")
	}
	switch level {
	case LevelFull:
		return nil
	case LevelRepositories:
	default:
		return invalid("detail")
	}
	defaults := defaultBranches(root)
	onDefault := func(worktree map[string]any, value any) bool {
		branch, _ := value.(string)
		repository, _ := worktree["repository"].(string)
		return branch != "" && defaults[repository] == branch
	}
	for _, path := range withheldAtRepositories {
		var allowed func(map[string]any, any) bool
		if path == worktreeBranch {
			allowed = onDefault
		}
		if carries(root, strings.Split(path, "."), allowed) {
			return invalid("%s is withheld at %s detail", path, level)
		}
	}
	return nil
}

// guardedNames are the object keys the `repositories` check reads: every
// segment of a withheld path, and what the default-branch exception reads.
var guardedNames = func() []string {
	names := []string{"repositories", "repository", "id", "default_branch"}
	for _, path := range withheldAtRepositories {
		for _, segment := range strings.Split(path, ".") {
			names = append(names, strings.TrimSuffix(segment, "[]"))
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}()

// strictReader decodes one JSON value token by token, so that what
// json.Unmarshal would hide is visible: a duplicate key, and, with foldCase,
// a key that only differs in case from a guarded name in an object the
// check reads (one whose path holds only guarded names).
type strictReader struct {
	decoder  *json.Decoder
	foldCase bool
}

// MaxEnvelopeDepth bounds how deeply CheckLevel lets an envelope nest. A
// real fleet document nests under ten levels; without the bound, a small,
// highly compressible envelope of deep chains would make the check build
// path strings quadratic in its depth, and with GOEXPERIMENT=nojsonv2 the
// decoder sets no depth limit of its own.
const MaxEnvelopeDepth = 64

// value reads the value at path, depth levels below the envelope's root. A
// path names only guarded keys; any other key is written as `*`, so an error
// never echoes envelope content.
func (reader *strictReader) value(path string, depth int) (any, error) {
	if depth > MaxEnvelopeDepth {
		return nil, invalid("envelope nests deeper than %d levels", MaxEnvelopeDepth)
	}
	token, err := reader.decoder.Token()
	if err != nil {
		return nil, invalid("envelope")
	}
	switch token {
	case json.Delim('{'):
		return reader.object(path, depth)
	case json.Delim('['):
		items := []any{}
		for reader.decoder.More() {
			item, err := reader.value(path+"[]", depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, reader.end()
	}
	return token, nil
}

func (reader *strictReader) object(path string, depth int) (any, error) {
	object := map[string]any{}
	for reader.decoder.More() {
		token, err := reader.decoder.Token()
		if err != nil {
			return nil, invalid("envelope")
		}
		key, _ := token.(string)
		segment, read := "*", reader.foldCase && !strings.Contains(path, "*")
		for _, name := range guardedNames {
			if key == name {
				segment = name
			} else if read && strings.EqualFold(key, name) {
				return nil, invalid("%s differs in case from a checked field", joinPath(path, name))
			}
		}
		if _, seen := object[key]; seen {
			return nil, invalid("%s has a duplicate key", objectPath(path))
		}
		child, err := reader.value(joinPath(path, segment), depth+1)
		if err != nil {
			return nil, err
		}
		object[key] = child
	}
	return object, reader.end()
}

// end reads the delimiter that closes an object or array.
func (reader *strictReader) end() error {
	if _, err := reader.decoder.Token(); err != nil {
		return invalid("envelope")
	}
	return nil
}

func joinPath(path, segment string) string {
	if path == "" {
		return segment
	}
	return path + "." + segment
}

func objectPath(path string) string {
	if path == "" {
		return "envelope"
	}
	return path
}

// defaultBranches maps each repository id to its default branch.
func defaultBranches(root map[string]any) map[string]string {
	defaults := map[string]string{}
	fleet, _ := root["fleet"].(map[string]any)
	repositories, _ := fleet["repositories"].([]any)
	for _, item := range repositories {
		repository, _ := item.(map[string]any)
		id, _ := repository["id"].(string)
		branch, _ := repository["default_branch"].(string)
		if id != "" && branch != "" {
			defaults[id] = branch
		}
	}
	return defaults
}

// carries reports whether node holds a value at the path segments, other
// than one allowed reports as permitted in its parent object. A non-null
// value of the wrong type on the way counts as carrying: a malformed
// envelope cannot hide a field.
func carries(node any, segments []string, allowed func(map[string]any, any) bool) bool {
	if node == nil {
		return false
	}
	object, ok := node.(map[string]any)
	if !ok {
		return true
	}
	key, each := strings.CutSuffix(segments[0], "[]")
	child := object[key]
	switch {
	case len(segments) == 1:
		return !empty(child) && (allowed == nil || !allowed(object, child))
	case !each:
		return carries(child, segments[1:], allowed)
	case child == nil:
		return false
	}
	items, ok := child.([]any)
	if !ok {
		return true
	}
	for _, item := range items {
		if carries(item, segments[1:], allowed) {
			return true
		}
	}
	return false
}

// empty reports whether value carries nothing: absent, null, "", [] or {}.
func empty(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return typed == ""
	case []any:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	}
	return false
}
