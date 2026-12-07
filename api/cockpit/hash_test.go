package cockpit

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

func TestSnapshotHashOfOneEnvelopeIsItsSHA256(t *testing.T) {
	t.Parallel()
	envelope := []byte(`{"fleet":{}}`)
	sum := sha256.Sum256(envelope)
	want := "sha256:" + hex.EncodeToString(sum[:])
	for _, taskKeyID := range []string{"", "0123456789abcdef"} {
		if got := SnapshotHash(envelope, nil, taskKeyID); got != want {
			t.Fatalf("SnapshotHash(envelope, nil, %q) = %s, want %s", taskKeyID, got, want)
		}
	}
	if !snapshotHash.MatchString(want) {
		t.Fatalf("%s is not a contract hash", want)
	}
}

func TestSnapshotHashOfAFullSnapshotCoversTheCopyAndTheTaskKeyID(t *testing.T) {
	t.Parallel()
	full, copied, id := []byte(`{"full":1}`), []byte(`{"repositories":1}`), "0123456789abcdef"
	digest := sha256.New()
	digest.Write([]byte("wb-cockpit-snapshot/v1"))
	for _, part := range [][]byte{full, copied, []byte(id)} {
		digest.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		digest.Write(part)
	}
	want := "sha256:" + hex.EncodeToString(digest.Sum(nil))
	got := SnapshotHash(full, copied, id)
	if got != want || !snapshotHash.MatchString(got) {
		t.Fatalf("SnapshotHash(full, copy, id) = %s, want %s", got, want)
	}
	if SnapshotHash(full, copied, "fedcba9876543210") == got {
		t.Fatal("a changed task key id alone must change the full hash")
	}
	if SnapshotHash(full, nil, "") == got || SnapshotHash(full, []byte(`{"repositories":2}`), id) == got {
		t.Fatal("the copy must change the full hash")
	}
	// Moving bytes between the parts changes the hash: the parts are length-prefixed.
	if SnapshotHash([]byte(`{"full":1}{`), []byte(`"repositories":1}`), id) == got {
		t.Fatal("the part boundaries must be part of the hash")
	}
}
