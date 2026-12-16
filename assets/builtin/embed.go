// Package assets embeds the builtin skill/agent files copied verbatim from
// the Python source (migration plan §3.1, §5.10). Go's embed patterns cannot
// reference parent directories, so the FS is declared here at the assets root.
package assets

import "embed"

// Builtin holds skills/*.md and agents/*.toml.
//
//go:embed skills agents
var Builtin embed.FS
