//go:build bundle

package bundle

import "embed"

// assets is filled by scripts/build.sh for the target being built.
//
//go:embed all:assets
var assets embed.FS
