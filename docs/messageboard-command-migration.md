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
