CREATE TABLE IF NOT EXISTS workbenchActors (
  actorID TEXT PRIMARY KEY NOT NULL,
  lastSeq INTEGER NOT NULL CHECK (lastSeq > 0)
) STRICT;
CREATE TABLE IF NOT EXISTS workbenchMessages (
  messageID TEXT PRIMARY KEY NOT NULL,
  checkoutID TEXT NOT NULL,
  checkoutIncarnation TEXT NOT NULL,
  legacyMessageID TEXT,
  body TEXT NOT NULL CHECK (length(CAST(body AS BLOB)) <= 65536),
  value TEXT NOT NULL CHECK (length(CAST(value AS BLOB)) + length(CAST(body AS BLOB)) <= 98304)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS wb_message_legacy ON workbenchMessages(checkoutIncarnation, legacyMessageID) WHERE legacyMessageID IS NOT NULL;
CREATE TABLE IF NOT EXISTS workbenchEntries (
  actorID TEXT NOT NULL,
  messageID TEXT NOT NULL,
  seq INTEGER NOT NULL,
  thread TEXT NOT NULL,
  checkoutID TEXT NOT NULL,
  checkoutIncarnation TEXT NOT NULL,
  joinID TEXT NOT NULL,
  pendingAck INTEGER NOT NULL,
  unread INTEGER NOT NULL,
  readAt TEXT,
  ackAt TEXT,
  PRIMARY KEY(actorID, messageID)
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS wb_entry_seq ON workbenchEntries(actorID, seq);
CREATE INDEX IF NOT EXISTS wb_entry_checkout ON workbenchEntries(actorID, checkoutID, seq);
CREATE INDEX IF NOT EXISTS wb_entry_thread ON workbenchEntries(actorID, thread, seq);
CREATE INDEX IF NOT EXISTS wb_entry_pending ON workbenchEntries(actorID, pendingAck, seq);
CREATE INDEX IF NOT EXISTS wb_entry_unread ON workbenchEntries(actorID, pendingAck, unread, seq);
CREATE INDEX IF NOT EXISTS wb_entry_checkout_pending ON workbenchEntries(actorID, checkoutID, pendingAck, seq);
CREATE INDEX IF NOT EXISTS wb_entry_checkout_unread ON workbenchEntries(actorID, checkoutID, pendingAck, unread, seq);
CREATE INDEX IF NOT EXISTS wb_entry_join_pending ON workbenchEntries(actorID, checkoutIncarnation, joinID, pendingAck, seq);
CREATE TABLE IF NOT EXISTS workbenchRequests (
  requestID TEXT PRIMARY KEY NOT NULL,
  actorID TEXT NOT NULL,
  operation TEXT NOT NULL,
  inputDigest TEXT NOT NULL,
  result TEXT NOT NULL,
  checkoutIncarnation TEXT NOT NULL,
  legacyKeyDigest TEXT,
  at TEXT NOT NULL
) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS wb_request_legacy ON workbenchRequests(checkoutIncarnation, legacyKeyDigest) WHERE legacyKeyDigest IS NOT NULL;
CREATE INDEX IF NOT EXISTS wb_request_checkout ON workbenchRequests(checkoutIncarnation, operation, requestID);
CREATE TABLE IF NOT EXISTS workbenchAllowances (
  sliceID INTEGER PRIMARY KEY NOT NULL,
  started INTEGER NOT NULL,
  chargedKiB INTEGER NOT NULL,
  posts INTEGER NOT NULL
) STRICT;
WITH RECURSIVE slices(id) AS (VALUES(0) UNION ALL SELECT id + 1 FROM slices WHERE id < 15)
INSERT INTO workbenchAllowances(sliceID, started, chargedKiB, posts)
SELECT id, unixepoch(), 1, 0 FROM slices;
PRAGMA user_version=1;
