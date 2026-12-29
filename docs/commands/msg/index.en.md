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

## Example
<!-- section: example -->

```sh
wb msg inbox --board local --worktree .
```

## Pitfalls
<!-- section: pitfalls -->

The shared decision workflow is a preview. An explicit non-local board refuses without opening a local inbox.

See the [command migration guide](https://github.com/sneat-dev/wb/blob/main/docs/messageboard-command-migration.md) if you are updating an existing script.

### Isolated pilot

The pilot uses a dedicated build and a disposable, owner-private projects root.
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
