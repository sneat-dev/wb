# Update scripts to use wb msg

Use the canonical `wb msg` spelling for everyday worktree messages. Keep the
same worktree, recipient, request key and exact message bytes when retrying an
existing send. The same receipt, outstanding inbox entries, acknowledgements
and owner notices remain in the existing local coordination store.

| Previous invocation | Current invocation |
| --- | --- |
| `wb worktree message send . --to-session SESSION --idempotency-key KEY --message-file -` | `wb msg send --board local --about-worktree . --to-session SESSION --idempotency-key KEY --message-file -` |
| `wb worktree message inbox .` | `wb msg inbox --board local --worktree .` |
| `wb worktree message ack . MESSAGE_ID` | `wb msg ack MESSAGE_ID --board local --worktree .` |

Update argument arrays as well as command strings. In an acknowledgement,
the message ID is now positional and the checkout follows `--worktree`.


## Default local MessageBoard upgrade

Normal projects-root MessageBoards already in use adopt the retention policy
in place, and existing worktree scopes and cursors keep their identities.
Upgrade all WB clients sharing that board before opening it with the new
release. Once its first retention sweep commits, older releases such as WB
0.237.0 refuse new sends and replies there.

For ordinary local MessageBoard mail, retry keys recover retained delivery
receipts. After all recipients read and acknowledge an item and the final
acknowledgement is at least 90 days old, its content can be removed. The key
rejects stale retransmission for 90 more days after cleanup. After its retry
record is removed, the same key can identify a new delivery. Keep legacy
inboxes explicitly scoped to their checkout when using `wb msg`.
