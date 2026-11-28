package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// FragmentDirName is the directory, next to the configuration file, where a plugin leaves what it needs the daemon to
// allow: one file for each plugin (`daemon.d/mailserver.yaml`). A fragment has the shape of the configuration file.
const FragmentDirName = "daemon.d"

// maxFragmentSize bounds a fragment: a file that large is not a configuration, and the daemon reads it for every order.
const maxFragmentSize = 1 << 20

// Rejected is a fragment that was not used, and why. Not using it can only allow less than what it said, never more.
type Rejected struct {
	File   string
	Reason string
}

// FragmentDir is the directory of the fragments of the configuration file at path.
func FragmentDir(path string) string { return filepath.Join(filepath.Dir(path), FragmentDirName) }

// LoadAll reads the configuration of the owner and the fragments of the plugins, and joins them.
//
// The file of the owner is read as LoadConfig does: a mistake in it is an error and none of it is used. A fragment is
// different: one with a mistake is refused as a whole and the rest go on, because refusing a fragment only allows less.
// The refused ones are in Config.Rejected, and `dym daemon --check-config` fails when there is one.
//
// A fragment is refused when:
//   - it has a mistake, or declares `privilege` (only the owner chooses what is put before a command);
//   - it declares an action, a compose project or a memory target that the owner's file or another fragment already
//     declares. Nobody wins a repeated name: every fragment that takes part is refused;
//   - it has a privileged action and the owner's file has no `privilege`.
//
// Services and logs of the fragments are added to the ones of the owner (the same name twice allows the same thing).
func LoadAll(path string) (Config, error) { return loadAll(path, "") }

// loadAll is LoadAll, leaving out the fragment called skip (the one that is going to be replaced).
func loadAll(path, skip string) (Config, error) {
	config, err := LoadConfig(path)
	if err != nil {
		return Config{}, err
	}

	fragments, rejected := readFragments(FragmentDir(path), skip)
	rejected = append(rejected, refuseConflicts(config, &fragments)...)
	rejected = append(rejected, refuseUnprivileged(config, &fragments)...)

	for _, f := range fragments {
		config = join(config, f.config)
	}
	sort.Slice(rejected, func(i, j int) bool { return rejected[i].File < rejected[j].File })
	config.Rejected = rejected
	return config, nil
}

type fragment struct {
	file   string
	config Config
}

// readFragments reads the files *.yaml of the directory, in order of name. A directory that is not there is no
// fragments. Only regular files count: a link, a directory or a device is not read.
func readFragments(dir, skip string) ([]fragment, []Rejected) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	var fragments []fragment
	var rejected []Rejected
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".yaml") || strings.HasPrefix(name, ".") || name == skip {
			continue
		}
		file := filepath.Join(dir, name)
		c, err := readFragment(file)
		if err != nil {
			rejected = append(rejected, Rejected{File: file, Reason: err.Error()})
			continue
		}
		fragments = append(fragments, fragment{file: file, config: c})
	}
	return fragments, rejected
}

func readFragment(file string) (Config, error) {
	info, err := os.Lstat(file)
	if err != nil {
		return Config{}, err
	}
	if !info.Mode().IsRegular() {
		return Config{}, errors.New("it is not a regular file")
	}
	if info.Size() > maxFragmentSize {
		return Config{}, fmt.Errorf("it is larger than %d bytes", maxFragmentSize)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return Config{}, err
	}

	var c Config
	decoder := yaml.NewDecoder(bytesReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil && !errors.Is(err, errEmptyDocument) && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	if len(c.Privilege) > 0 {
		return Config{}, errors.New("privilege can only be set in the file of the owner")
	}
	if err := c.validate(false); err != nil {
		return Config{}, err
	}
	return c, nil
}

// keys are what has to be unique across the owner's file and the fragments.
func keys(c Config) []string {
	var keys []string
	for name := range c.Actions {
		keys = append(keys, "action "+name)
	}
	for _, p := range c.Compose {
		keys = append(keys, "compose "+p.Path)
	}
	for _, m := range c.Memory {
		keys = append(keys, "memory "+m.Manager+"\x00"+m.Service+"\x00"+m.Path)
	}
	return keys
}

func refuseConflicts(owner Config, fragments *[]fragment) []Rejected {
	owned := map[string]bool{}
	for _, k := range keys(owner) {
		owned[k] = true
	}
	users := map[string][]string{}
	for _, f := range *fragments {
		for _, k := range keys(f.config) {
			users[k] = append(users[k], f.file)
		}
	}

	why := map[string]string{}
	for k, files := range users {
		display := strings.ReplaceAll(k, "\x00", " ")
		if owned[k] {
			for _, file := range files {
				why[file] = fmt.Sprintf("%s is already declared by the file of the owner", display)
			}
			continue
		}
		if len(files) > 1 {
			for _, file := range files {
				why[file] = fmt.Sprintf("%s is declared by more than one file in %s", display, FragmentDirName)
			}
		}
	}
	return drop(fragments, why)
}

func refuseUnprivileged(owner Config, fragments *[]fragment) []Rejected {
	if len(owner.Privilege) > 0 {
		return nil
	}
	why := map[string]string{}
	for _, f := range *fragments {
		for name, a := range f.config.Actions {
			if a.Privileged {
				why[f.file] = fmt.Sprintf("action %s is privileged and the file of the owner has no privilege", name)
			}
		}
	}
	return drop(fragments, why)
}

// drop takes the fragments in why out of the list and says why.
func drop(fragments *[]fragment, why map[string]string) []Rejected {
	if len(why) == 0 {
		return nil
	}
	var kept []fragment
	var rejected []Rejected
	for _, f := range *fragments {
		if reason, refused := why[f.file]; refused {
			rejected = append(rejected, Rejected{File: f.file, Reason: reason})
			continue
		}
		kept = append(kept, f)
	}
	*fragments = kept
	return rejected
}

// join adds a fragment to the configuration. The conflicts have been refused before, so nothing is overwritten.
func join(c, f Config) Config {
	c.Memory = append(c.Memory, f.Memory...)
	c.Compose = append(c.Compose, f.Compose...)
	if len(f.Services) > 0 && c.Services == nil {
		c.Services = map[string][]string{}
	}
	for manager, names := range f.Services {
		for _, name := range names {
			if !includes(c.Services[manager], name) {
				c.Services[manager] = append(c.Services[manager], name)
			}
		}
	}
	if len(f.Actions) > 0 && c.Actions == nil {
		c.Actions = map[string]ActionConfig{}
	}
	for name, a := range f.Actions {
		c.Actions[name] = a
	}
	for _, file := range f.Logs.Files {
		if !includes(c.Logs.Files, file) {
			c.Logs.Files = append(c.Logs.Files, file)
		}
	}
	for _, unit := range f.Logs.Units {
		if !includes(c.Logs.Units, unit) {
			c.Logs.Units = append(c.Logs.Units, unit)
		}
	}
	return c
}

// rejectedHint tells, at the end of an error, that a fragment which was not used may be the reason.
func (c Config) rejectedHint() string {
	if len(c.Rejected) == 0 {
		return ""
	}
	files := make([]string, 0, len(c.Rejected))
	for _, r := range c.Rejected {
		files = append(files, filepath.Base(r.File))
	}
	return " These files of " + FragmentDirName + " were not used: " + strings.Join(files, ", ") + " (dym daemon --check-config says why)."
}

// Fragment is a fragment that has been checked to be put in daemon.d.
type Fragment struct {
	Config Config
}

// CheckFragment says whether the file can be put in daemon.d as `<name>.yaml` next to the configuration file at
// configPath: it has no mistake, it does not set the privilege, and it declares nothing that the file of the owner or
// the other fragments already declare (the fragment that it would replace does not count). It is what `dym plugin
// install` asks before changing anything, so that a conflict is found when it is installed and not when it is used.
func CheckFragment(configPath, name, file string) (Fragment, error) {
	c, err := readFragment(file)
	if err != nil {
		return Fragment{}, err
	}
	others, err := loadAll(configPath, name+".yaml")
	if err != nil {
		return Fragment{}, err
	}
	taken := map[string]bool{}
	for _, k := range keys(others) {
		taken[k] = true
	}
	for _, k := range keys(c) {
		if taken[k] {
			return Fragment{}, fmt.Errorf("%s is already declared by the configuration of this host", strings.ReplaceAll(k, "\x00", " "))
		}
	}
	for actionName, a := range c.Actions {
		if a.Privileged && len(others.Privilege) == 0 {
			return Fragment{}, fmt.Errorf("action %s is privileged and the file of the owner has no privilege", actionName)
		}
	}
	return Fragment{Config: c}, nil
}
