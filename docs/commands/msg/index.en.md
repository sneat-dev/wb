---
command: wb msg
---

## What it is for
<!-- section: what-it-is-for -->

Exchange local messages with sessions joined to a Workbench checkout.

## When to use it
<!-- section: when-to-use-it -->

Use this command family for local coordination. An existing local checkout uses the same inbox, request keys and owner notices with the new command spelling.

Because local messages are private, invoke this command from a live registered WB session.

New WB-created worktrees on macOS and Linux use local MessageBoard
automatically. On other platforms, continue using checkout-scoped legacy
messaging. Take ownership and have peers join before sending. Use
`--to-worktree` to broadcast to the joined sessions, or `--to-session` with
`--about-worktree` to send directly. Use `wb msg history`, `thread`, `reply`,
`read` and `ack` to follow the conversation.

Existing worktrees use their original inbox. Select one explicitly with
`--worktree` for inbox and ack, or `--about-worktree` for direct sends. An
unscoped MessageBoard inbox covers only the MessageBoard checkouts the
invoking session has joined. Resuming a checkout preserves its original
authority. If an interrupted creation is recovered without its immutable
MessageBoard marker, the recovered checkout uses legacy messaging.

A MessageBoard worktree supports up to 32 participants. A local board admits
new messages for 30 days, subject to its capacity limits. Existing history
and acknowledgements remain available after that window.

## Example
<!-- section: example -->

```sh
wb msg inbox --board local --worktree .
```

## Pitfalls
<!-- section: pitfalls -->

The shared decision workflow requires an explicitly configured isolated fixture. A missing or mismatched named board refuses before opening a local inbox.

Upgrade all WB clients that share the projects root before creating its
first MessageBoard worktree. Workspace initialization occurs before checkout
publication, so even a failed creation after initialization establishes the
upgrade boundary. WB 0.236.0 sees the private board directory and
refuses local collaboration there because it expects an explicitly isolated
pilot. A current WB client continues to use each older worktree's legacy
inbox.

See the [command migration guide](https://github.com/sneat-dev/wb/blob/main/docs/messageboard-command-migration.md) if you are updating an existing script.

### Isolated pilot

Dedicate a copy of WB that includes `wb msg` to the pilot. Use a disposable,
owner-private projects root under the system temporary directory.
The root, its `.wb` directory and the `.wb/messageboard` directory must already
exist and be accessible only to the OS owner. Use newly created WB worktrees
with their Git metadata inside that root. Start the pilot sessions with
`WB_MESSAGEBOARD_PILOT_ROOT` pointing to the same projects root they pass to
Workbench and `WB_MESSAGEBOARD_PILOT_KEY` set to the same private hex-encoded
32-byte key. Keep this key private and stable while using the board.

Take ownership, then join from each participating registered session. From one
of those sessions, with the current directory set to the pilot checkout:

```sh
wb msg send --board local --to-worktree . "Checks passed. Ready for review."
```

Pilot directories and snapshots are fenced so ordinary local mail stays in its
existing store. Keep working agreements and worktree ownership in the custody
commands. The separate successor input command remains `wb session send`.


### Isolated shared fixture

Use a named board with a Cockpit loopback fixture that has already enrolled the
invoking WB agent session. Set `WB_MESSAGEBOARD_SHARED_PILOT` to an owner-only
regular configuration file directly inside the disposable projects root. Its
fields are `board`, `base_url`, `space_id`, `session_id` and `token`. Use the
fixture URL and space ID, the exact registered session ID and its scoped
agent token. Keep the token inside the private file.

Start each shared command with the same explicit `--board` name. Supply a stable
`--idempotency-key` before asking, replying, answering or cancelling. Use opaque
shared context IDs, such as the checkout ID shown in the fixture. The
ordinary local checkout path belongs on the local board.
