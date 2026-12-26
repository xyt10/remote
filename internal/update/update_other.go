//go:build !darwin

package update

import "context"

// unpack: the download is the program.
func unpack(_ context.Context, path, _ string) (string, func(), error) {
	return path, func() {}, nil
}
