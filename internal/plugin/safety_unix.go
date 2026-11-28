//go:build !windows

package plugin

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// checkDir: the directory has to be one nobody else can change.
func (l Locations) checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("it is not a directory")
	}
	return l.checkOwnerAndMode(info, "directory")
}

// checkProgram: a regular file (a link is not followed), executable, and nobody else could have written it.
func (l Locations) checkProgram(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("it is not a regular file (a link is never followed)")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errors.New("it is not executable")
	}
	return l.checkOwnerAndMode(info, "file")
}

// A plugin runs with what the user who runs dym can do (and with the secret of the host), so whoever could write it
// could use that: it has to belong to who runs dym or to root, and nobody else may write it.
func (l Locations) checkOwnerAndMode(info os.FileInfo, what string) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot tell who owns it")
	}
	if int(stat.Uid) != l.Euid && stat.Uid != 0 {
		return fmt.Errorf("the %s belongs to somebody else (uid %d)", what, stat.Uid)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("the %s can be written by others (mode %o)", what, info.Mode().Perm())
	}
	return nil
}
