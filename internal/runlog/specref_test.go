package runlog

import (
	"encoding/json"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

func TestRecorderSpecRef(t *testing.T) {
	t.Parallel()

	rec := &Recorder{event: Event{SchemaVersion: EventSchemaVersion, EffortID: "effort-003b"}}
	if err := rec.RecordSpecRef(nil); err != nil {
		t.Fatalf("RecordSpecRef(nil) = %v, want nil", err)
	}
	if err := rec.RecordSpecRef(&worktreeclaims.SpecRef{Provider: "bad"}); err == nil {
		t.Fatal("expected invalid SpecRef to fail")
	}

	valid := &worktreeclaims.SpecRef{
		Provider: "specscore",
		Scope:    "github.com/sneat-dev/wb",
		Kind:     "effort",
		ID:       "effort-003b",
	}
	if err := rec.RecordSpecRef(valid); err != nil {
		t.Fatalf("RecordSpecRef(valid) = %v", err)
	}
	data, err := json.Marshal(rec.event)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded Event
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if decoded.SpecRef == nil || decoded.SpecRef.ID != "effort-003b" || decoded.EffortID != "effort-003b" {
		t.Fatalf("unexpected decoded event: %+v", decoded)
	}
}
