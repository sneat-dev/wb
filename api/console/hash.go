package console

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
)

// snapshotHashDomain separates the two-envelope hash from a plain SHA-256 of
// any envelope.
const snapshotHashDomain = "wb-console-snapshot/v1"

// SnapshotHash is a snapshot request's `hash`, the one definition the daemon
// and Console share (console-connect#req:publish-on-change). A request that sends
// one envelope hashes it alone: SHA-256 of envelope. A `full` request that
// also carries repositoriesEnvelope hashes the domain string, then the
// envelope, the repositories envelope and the task key id, each preceded by
// its length as an 8-byte big-endian integer, so a changed task key id alone
// changes the hash. taskKeyID is ignored when repositoriesEnvelope is empty.
func SnapshotHash(envelope, repositoriesEnvelope []byte, taskKeyID string) string {
	if len(repositoriesEnvelope) == 0 {
		sum := sha256.Sum256(envelope)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte(snapshotHashDomain))
	for _, part := range [][]byte{envelope, repositoriesEnvelope, []byte(taskKeyID)} {
		_, _ = digest.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		_, _ = digest.Write(part)
	}
	return "sha256:" + hex.EncodeToString(digest.Sum(nil))
}
