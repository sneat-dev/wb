package cockpit

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// reducedEnvelope is a repositories-level envelope as the daemon sends it:
// repository identities, keyed tasks, and a worktree on the default branch.
const reducedEnvelope = `{"schema_version":1,"machine":"macbook","fleet":{
	"repositories":[{"id":"r1","name":"acme/widgets","default_branch":"main"}],
	"worktrees":[{"id":"wt-1","repository":"r1","branch":"main","task_key":"k1"},
		{"id":"wt-2","repository":"r1","name":"","task":null,"stream":""}],
	"pull_requests":[{"id":"p1","repository":"r1","number":7,"worktree":"","branch":""}],
	"agents":[{"id":"a1","kind":"claude","state":"running","worktrees":[],"task_key":"k1"}],
	"throughput":{"window_days":7,"slowest":[{"task_key":"k1","duration_seconds":90}]}}}`

func TestCheckLevelAcceptsTheReducedEnvelopeAtRepositories(t *testing.T) {
	t.Parallel()
	if err := CheckLevel(json.RawMessage(reducedEnvelope), LevelRepositories); err != nil {
		t.Fatalf("CheckLevel(reduced) = %v", err)
	}
	if err := CheckLevel(json.RawMessage(`{"machine":"macbook"}`), LevelRepositories); err != nil {
		t.Fatalf("CheckLevel(no fleet) = %v", err)
	}
}

func TestCheckLevelRefusesEachWithheldFieldAtRepositoriesAndNamesOnlyItsPath(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"fleet.worktrees[].name":             `{"fleet":{"worktrees":[{"name":"secret-value"}]}}`,
		"fleet.worktrees[].task":             `{"fleet":{"worktrees":[{},{"task":"secret-value"}]}}`,
		"fleet.worktrees[].stream":           `{"fleet":{"worktrees":[{"stream":"secret-value"}]}}`,
		"fleet.worktrees[].branch":           `{"fleet":{"repositories":[{"id":"r1","default_branch":"main"}],"worktrees":[{"repository":"r1","branch":"secret-value"}]}}`,
		"fleet.pull_requests[].worktree":     `{"fleet":{"pull_requests":[{"worktree":"secret-value"}]}}`,
		"fleet.pull_requests[].branch":       `{"fleet":{"pull_requests":[{"branch":"secret-value"}]}}`,
		"fleet.pull_requests[].title":        `{"fleet":{"pull_requests":[{"title":"secret-value"}]}}`,
		"fleet.pull_requests[].failed_check": `{"fleet":{"pull_requests":[{"failed_check":"secret-value"}]}}`,
		"fleet.agents[].task":                `{"fleet":{"agents":[{"task":"secret-value"}]}}`,
		"fleet.agents[].worktrees":           `{"fleet":{"agents":[{"worktrees":["secret-value"]}]}}`,
		"fleet.throughput.slowest[].task":    `{"fleet":{"throughput":{"slowest":[{"task":"secret-value"}]}}}`,
	}
	for _, path := range WithheldAtRepositories() {
		envelope, ok := cases[path]
		if !ok {
			t.Errorf("no case for withheld path %s", path)
			continue
		}
		err := CheckLevel(json.RawMessage(envelope), LevelRepositories)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), path) {
			t.Errorf("CheckLevel(%s) = %v, want ErrInvalid naming the path", path, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret-value") {
			t.Errorf("CheckLevel(%s) leaks the value: %v", path, err)
		}
		if err := CheckLevel(json.RawMessage(envelope), LevelFull); err != nil {
			t.Errorf("CheckLevel(%s, full) = %v", path, err)
		}
	}
}

func TestCheckLevelAllowsABranchOnlyWhenItIsTheWorktreeRepositorysDefault(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		// The default branch of a different repository is still a chosen name.
		`{"fleet":{"repositories":[{"id":"r1","default_branch":"main"},{"id":"r2","default_branch":"trunk"}],"worktrees":[{"repository":"r2","branch":"main"}]}}`: false,
		`{"fleet":{"repositories":[{"id":"r1","default_branch":"main"}],"worktrees":[{"repository":"r1","branch":"main"}]}}`:                                      true,
		`{"fleet":{"repositories":[{"id":"r1"}],"worktrees":[{"repository":"r1","branch":"main"}]}}`:                                                              false,
		`{"fleet":{"worktrees":[{"branch":"main"}]}}`:                                                                   false,
		`{"fleet":{"repositories":[{"id":"r1","default_branch":"main"}],"worktrees":[{"repository":"r1","branch":7}]}}`: false,
	}
	for envelope, allowed := range cases {
		err := CheckLevel(json.RawMessage(envelope), LevelRepositories)
		if (err == nil) != allowed {
			t.Errorf("CheckLevel(%s) = %v, want allowed=%v", envelope, err, allowed)
		}
	}
}

func TestCheckLevelRefusesAMalformedShapeOnAWithheldPath(t *testing.T) {
	t.Parallel()
	for _, envelope := range []string{
		`{"fleet":"secret-value"}`,
		`{"fleet":{"worktrees":{"task":"secret-value"}}}`,
		`{"fleet":{"worktrees":["secret-value"]}}`,
		`{"fleet":{"agents":[{"task":7}]}}`,
		`{"fleet":{"agents":[{"task":{"name":"secret-value"}}]}}`,
		`{"fleet":{"throughput":[{"slowest":[]}]}}`,
	} {
		if err := CheckLevel(json.RawMessage(envelope), LevelRepositories); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckLevel(%s) = %v, want ErrInvalid", envelope, err)
		}
	}
	for _, envelope := range []string{
		`{"fleet":null}`,
		`{"fleet":{"worktrees":null,"throughput":null}}`,
		`{"fleet":{"agents":[null,{"task":{}}]}}`,
	} {
		if err := CheckLevel(json.RawMessage(envelope), LevelRepositories); err != nil {
			t.Errorf("CheckLevel(%s) = %v, want nil: nothing is carried", envelope, err)
		}
	}
}

func TestCheckLevelRefusesANonObjectEnvelopeAndAnUnknownLevel(t *testing.T) {
	t.Parallel()
	for _, envelope := range []string{``, `null`, `[]`, `"x"`, `{`} {
		if err := CheckLevel(json.RawMessage(envelope), LevelFull); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckLevel(%q) = %v, want ErrInvalid", envelope, err)
		}
	}
	err := CheckLevel(json.RawMessage(`{}`), Level("everything"))
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "detail") {
		t.Errorf("CheckLevel(unknown level) = %v, want ErrInvalid naming detail", err)
	}
}

func TestSnapshotRequestValidateRefusesAnEnvelopeAboveItsDetail(t *testing.T) {
	t.Parallel()
	request := SnapshotRequest{SchemaVersion: SchemaVersion, Detail: LevelRepositories, TaskKeyID: "0123456789abcdef",
		ObservedAt: testTime, Hash: testHash, Envelope: json.RawMessage(`{"fleet":{"agents":[{"task":"secret-value"}]}}`)}
	if err := request.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Validate(task name at repositories) = %v, want ErrInvalid", err)
	}
	request.Detail, request.TaskKeyID = LevelFull, ""
	if err := request.Validate(); err != nil {
		t.Fatalf("Validate(task name at full) = %v", err)
	}
}

func TestWithheldAtRepositoriesReturnsACopy(t *testing.T) {
	t.Parallel()
	paths := WithheldAtRepositories()
	paths[0] = "changed"
	if again := WithheldAtRepositories(); again[0] == "changed" || !slices.Equal(again, withheldAtRepositories) {
		t.Fatalf("WithheldAtRepositories shares its backing array: %v", again)
	}
}

func TestCheckLevelRefusesDuplicateKeysAtEveryLevelAndNamesOnlyThePath(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`{"fleet":{"agents":[{"task":"secret-value"}]},"fleet":{}}`:                         "envelope has a duplicate key",
		`{"fleet":{"worktrees":[{"task":"","task":"secret-value"}]}}`:                       "fleet.worktrees[] has a duplicate key",
		`{"fleet":{"nodesByKind":{"secret-key":1,"secret-key":2}}}`:                         "fleet.* has a duplicate key",
		`{"fleet":{"throughput":{"slowest":[{"task_key":"k","task_key":"secret-value"}]}}}`: "fleet.throughput.slowest[] has a duplicate key",
	}
	for envelope, want := range cases {
		for _, level := range []Level{LevelRepositories, LevelFull} {
			err := CheckLevel(json.RawMessage(envelope), level)
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
				t.Errorf("CheckLevel(%s, %s) = %v, want %q", envelope, level, err, want)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("CheckLevel(%s, %s) leaks content: %v", envelope, level, err)
			}
		}
	}
}

func TestCheckLevelRefusesACaseVariantOfACheckedNameAtRepositories(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`{"fleet":{"worktrees":[{"Task":"secret-value"}]}}`:                         "fleet.worktrees[].task differs in case",
		`{"Fleet":{"agents":[{"task":"secret-value"}]}}`:                            "fleet differs in case",
		`{"fleet":{"Agents":[{"task":"secret-value"}]}}`:                            "fleet.agents differs in case",
		`{"fleet":{"pull_requests":[{"FAILED_CHECK":"secret-value"}]}}`:             "fleet.pull_requests[].failed_check differs in case",
		`{"fleet":{"worktrees":[{"repository":"r1","Repository":"secret-value"}]}}`: "fleet.worktrees[].repository differs in case",
		// U+017F folds to "s", as Go's case-insensitive field matching treats it.
		`{"fleet":{"worktrees":[{"ſtream":"secret-value"}]}}`: "fleet.worktrees[].stream differs in case",
	}
	for envelope, want := range cases {
		err := CheckLevel(json.RawMessage(envelope), LevelRepositories)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckLevel(%s) = %v, want %q", envelope, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("CheckLevel(%s) leaks content: %v", envelope, err)
		}
		if err := CheckLevel(json.RawMessage(envelope), LevelFull); err != nil {
			t.Errorf("CheckLevel(%s, full) = %v; full withholds nothing", envelope, err)
		}
	}
	if err := CheckLevel(json.RawMessage(`{"fleet":{"repositories":[{"code":{"kinds":{"Task":1,"Name":2}}}]},"Machine":"m"}`), LevelRepositories); err != nil {
		t.Errorf("a case variant inside an object no withheld path reads is not refused: %v", err)
	}
}

func TestCheckLevelRefusesMalformedAndOverlyDeepEnvelopes(t *testing.T) {
	t.Parallel()
	deep := `{"fleet":` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `}`
	for _, envelope := range []string{`{"fleet":[1`, `{"fleet":{"a":1`, `{"a":1`, `{1:2}`, `{"a":}`, `{"a":1]`, `["x"}`, `{"fleet":["x"}}`, `{} {}`, `{}x`, `[]`, `null`, ``, deep} {
		for _, level := range []Level{LevelRepositories, LevelFull} {
			if err := CheckLevel(json.RawMessage(envelope), level); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "envelope") {
				t.Errorf("CheckLevel(%.40s, %s) = %v", envelope, level, err)
			}
		}
	}
	if err := CheckLevel(json.RawMessage(`{"fleet":{"worktrees":[{"id":"a","count":12.5,"ok":true,"x":null}]}}`), LevelRepositories); err != nil {
		t.Errorf("numbers, booleans and null decode: %v", err)
	}
}

// The depth bound is exact: the envelope's root is depth 0, and a value at
// MaxEnvelopeDepth is read while one below it is refused, before the check
// builds a path for it.
func TestCheckLevelBoundsEnvelopeDepth(t *testing.T) {
	t.Parallel()
	nested := func(levels int) json.RawMessage {
		// {"x": [ ... [ 1 ] ... ] } puts the innermost value at depth levels.
		return json.RawMessage(`{"x":` + strings.Repeat("[", levels-1) + "1" + strings.Repeat("]", levels-1) + `}`)
	}
	for _, level := range []Level{LevelRepositories, LevelFull} {
		if err := CheckLevel(nested(MaxEnvelopeDepth), level); err != nil {
			t.Errorf("CheckLevel at depth %d, %s: %v", MaxEnvelopeDepth, level, err)
		}
		err := CheckLevel(nested(MaxEnvelopeDepth+1), level)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "deeper than") {
			t.Errorf("CheckLevel at depth %d, %s = %v, want the depth refusal", MaxEnvelopeDepth+1, level, err)
		}
	}
}

// Many deep chains in one small envelope stay cheap: the check stops at the
// depth bound instead of walking each chain to the decoder's own limit.
func TestCheckLevelOfDeepChainsStaysCheap(t *testing.T) { //nolint:paralleltest // testing.AllocsPerRun refuses to run in a parallel test
	chain := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	many := json.RawMessage(`{"x":[` + strings.TrimSuffix(strings.Repeat(chain+",", 50), ",") + `]}`)
	allocs := testing.AllocsPerRun(1, func() { _ = CheckLevel(many, LevelRepositories) })
	if allocs > 20000 {
		t.Errorf("CheckLevel of deep chains allocated %.0f times, want it bounded by the depth limit", allocs)
	}
}
