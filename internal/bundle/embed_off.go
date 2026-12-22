//go:build !bundle

package bundle

import "embed"

// Without the bundle tag nothing is embedded.
var assets embed.FS
