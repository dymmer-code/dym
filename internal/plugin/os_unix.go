//go:build !windows

package plugin

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// openNoFollow opens the file refusing to follow a link at the end of the path.
func openNoFollow(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func (l Locations) checkSecretOwner(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot tell who owns it")
	}
	if int(stat.Uid) != l.Euid {
		return fmt.Errorf("it belongs to uid %d, not to who runs dym", stat.Uid)
	}
	return nil
}

// Exec replaces this process with the plugin, as `git` does with its subcommands: what the plugin prints and the code
// it ends with are the ones of the command that the user typed.
func Exec(path string, argv, env []string) error { return syscall.Exec(path, argv, env) }
