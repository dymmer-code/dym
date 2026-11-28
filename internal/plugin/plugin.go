// Package plugin finds and runs the plugins of dym: programs called dym-<name> that give `dym <name> ...` its own
// commands. A plugin is code of the owner of the host, so it is only looked for where the owner puts programs, never in
// the PATH, and only if nobody else could have changed it.
package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Prefix is what a program has to start with to be a plugin: `dym mailserver` runs `dym-mailserver`.
const Prefix = "dym-"

// SystemDir is where the plugins of a host are installed by root.
const SystemDir = "/usr/local/libexec/dym"

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidName says whether a text can be the name of a plugin: lowercase letters, digits and dashes, starting with a
// letter, so that it can never be a path, an option or a name that has other meaning for a shell.
func ValidName(name string) bool {
	return namePattern.MatchString(name) && !strings.HasSuffix(name, "-")
}

// Plugin is a program found in one of the directories of plugins.
type Plugin struct {
	Name string
	Path string
	Dir  string
}

// SecretKinds says which profile each plugin works with: `mailserver` with the mail server of the host and `webserver`
// with its web server. A plugin that is not here has no profile and is given no secret. Each kind has its own secret,
// so that a host that is both has two, and the plugin of one never sees the other's.
var SecretKinds = map[string]string{"mailserver": "mail", "webserver": "web"}

// SecretFile is the file with the secret of the profile of one kind (`mail` or `web`) of this host.
func (l Locations) SecretFile(kind string) string {
	return filepath.Join(l.SecretDir, "profile-secret-"+kind)
}

// Locations are where plugins live and where the secrets of the profiles are.
type Locations struct {
	// Dirs are searched in order. For root it is only SystemDir; for any other user, their own directory and then
	// SystemDir (whose owner is root, so it is as safe as it is for root).
	Dirs []string
	// UserDir is where a user who is not root installs plugins; empty for root.
	UserDir string
	// ConfigDir is where the fragments of the daemon of this user go (the directory of daemon.yaml).
	ConfigDir string
	// RegistryDir is where what each plugin installed is written down.
	RegistryDir string
	// SudoersDir is where the line of sudoers of a plugin goes; empty when this user cannot write there.
	SudoersDir string
	// SecretDir is where the secrets of the profiles of this host are, one file for each kind of server.
	SecretDir string
	// Euid is who runs dym.
	Euid int
}

// DefaultLocations are the places for whoever runs dym.
func DefaultLocations() Locations {
	euid := os.Geteuid()
	if euid == 0 {
		return Locations{
			Dirs:        []string{SystemDir},
			ConfigDir:   "/etc/dym",
			RegistryDir: "/var/lib/dym/plugins",
			SudoersDir:  "/etc/sudoers.d",
			SecretDir:   "/usr/local/etc/dym",
			Euid:        euid,
		}
	}
	home, _ := os.UserHomeDir()
	config, _ := os.UserConfigDir()
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" && home != "" {
		data = filepath.Join(home, ".local", "share")
	}
	userDir := ""
	if home != "" {
		userDir = filepath.Join(home, ".local", "libexec", "dym")
	}
	locations := Locations{
		UserDir:     userDir,
		ConfigDir:   filepath.Join(config, "dym"),
		RegistryDir: filepath.Join(data, "dym", "plugins"),
		SecretDir:   filepath.Join(config, "dym"),
		Euid:        euid,
	}
	if userDir != "" {
		locations.Dirs = append(locations.Dirs, userDir)
	}
	locations.Dirs = append(locations.Dirs, SystemDir)
	return locations
}

// ErrNotFound is what Find says when no directory has the plugin.
var ErrNotFound = errors.New("plugin not found")

// Find looks for the plugin in the directories, in order. A program that is in a directory but is not safe is an error
// that says why; it is never skipped to run another one further on.
func (l Locations) Find(name string) (Plugin, error) {
	if !ValidName(name) {
		return Plugin{}, fmt.Errorf("%q is not a valid plugin name", name)
	}
	for _, dir := range l.Dirs {
		path := filepath.Join(dir, Prefix+name)
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		if err := l.checkDir(dir); err != nil {
			return Plugin{}, fmt.Errorf("%s: %w", dir, err)
		}
		if err := l.checkProgram(path); err != nil {
			return Plugin{}, fmt.Errorf("%s: %w", path, err)
		}
		return Plugin{Name: name, Path: path, Dir: dir}, nil
	}
	return Plugin{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// List says which plugins are in the directories. A name that is in two directories is the one that Find would run.
// It only reads names: whether each one is safe to run is Find's to say.
func (l Locations) List() []Plugin {
	seen := map[string]bool{}
	var plugins []Plugin
	for _, dir := range l.Dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name, ok := strings.CutPrefix(entry.Name(), Prefix)
			if !ok || !ValidName(name) || seen[name] {
				continue
			}
			seen[name] = true
			plugins = append(plugins, Plugin{Name: name, Path: filepath.Join(dir, entry.Name()), Dir: dir})
		}
	}
	sort.Slice(plugins, func(i, j int) bool { return plugins[i].Name < plugins[j].Name })
	return plugins
}
