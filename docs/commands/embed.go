// Package commanddocs embeds the hand-written WB command pages into the wb
// binary, so `wb commands --format json --full` exports them from any
// installed copy, not only from a checkout of this repository.
//
// Each public command has a directory mirroring its reference URL,
// docs/commands/<word>/…/, holding index.en.md (required) and optional
// translations index.<lang>.md. The root command's page is
// docs/commands/index.en.md. cmdcatalog.LintContent checks the pages against
// the command tree.
package commanddocs

import "embed"

// FS holds every file in this directory tree. Keep this the only embed
// directive over docs/commands.
//
//go:embed *
var FS embed.FS
