//go:build windows

package plugin

import (
	"errors"
	"os"
)

func openNoFollow(path string) (*os.File, error) {
	return nil, errors.New("plugins are not supported on Windows")
}

func (l Locations) checkSecretOwner(os.FileInfo) error {
	return errors.New("plugins are not supported on Windows")
}

// Exec is not available on Windows.
func Exec(string, []string, []string) error {
	return errors.New("plugins are not supported on Windows")
}
