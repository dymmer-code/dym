//go:build windows

package plugin

import "errors"

func (l Locations) checkDir(string) error { return errors.New("plugins are not supported on Windows") }
func (l Locations) checkProgram(string) error {
	return errors.New("plugins are not supported on Windows")
}
