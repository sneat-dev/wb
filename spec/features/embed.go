// Package featurespecs embeds the manifest of WB feature specifications into
// the wb binary, so the full command export (`wb commands --format json
// --full`) can list every feature id with its status from any installed copy.
// The documentation site checks spec ownership against that list.
//
// Only the manifest is embedded, not the READMEs: the export needs nothing
// else, and a prose edit to a feature README then changes no input of the
// binary, so it selects only the focused contract checks in CI. The manifest
// is generated from spec/features/<id>/README.md; cmd/wb's
// TestFeatureSpecManifestIsFresh fails when it is stale and names the command
// that regenerates it.
package featurespecs

import _ "embed"

// Manifest is spec/features/manifest.json. Keep this the only embed
// directive over spec/features.
//
//go:embed manifest.json
var Manifest []byte
