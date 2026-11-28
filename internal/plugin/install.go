package plugin

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dymmer-code/dym/internal/daemon"
	"gopkg.in/yaml.v3"
)

// ManifestFile is the file that describes a package of a plugin.
const ManifestFile = "plugin.yaml"

// Manifest describes what a package installs:
//
//	name: mailserver               # the plugin is run as `dym mailserver ...`
//	version: 0.1.0
//	program: dym-mailserver        # the executable, a file of the package
//	daemon: mailserver.yaml        # optional: what the daemon has to allow (a fragment of daemon.d)
//	sudoers: mailserver.sudoers    # optional, only when root installs: lines for /etc/sudoers.d
type Manifest struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	Program string `yaml:"program"`
	Daemon  string `yaml:"daemon"`
	Sudoers string `yaml:"sudoers"`
}

var (
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,63}$`)
	filePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

const (
	maxPackageFile = 64 << 20 // the biggest file of a package
	maxPackageSize = 128 << 20
	maxSudoers     = 16 << 10
)

// ReadManifest reads and checks the manifest of the package in dir. The files it names are files of the package, never
// paths: no directory, no `..`, no link.
func ReadManifest(dir string) (Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return Manifest{}, fmt.Errorf("the package has no %s: %w", ManifestFile, err)
	}
	var m Manifest
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	if !ValidName(m.Name) {
		return Manifest{}, fmt.Errorf("%s: %q is not a valid plugin name", ManifestFile, m.Name)
	}
	if !versionPattern.MatchString(m.Version) {
		return Manifest{}, fmt.Errorf("%s: %q is not a valid version", ManifestFile, m.Version)
	}
	if m.Program == "" {
		return Manifest{}, fmt.Errorf("%s: program is required", ManifestFile)
	}
	for key, file := range map[string]string{"program": m.Program, "daemon": m.Daemon, "sudoers": m.Sudoers} {
		if file != "" && !filePattern.MatchString(file) {
			return Manifest{}, fmt.Errorf("%s: %s: %q must be the name of a file of the package", ManifestFile, key, file)
		}
	}
	return m, nil
}

// Plan is what installing a package would do, to be shown before anything changes.
type Plan struct {
	Manifest Manifest
	// Destinations: where each file goes. Fragment and Sudoers are empty when the package has none.
	Program  string
	Fragment string
	Sudoers  string
	Registry string
	// What the package asks the daemon to allow, and the lines of sudoers.
	Actions      []string
	Privileged   []string
	Services     []string
	Logs         []string
	SudoersLines []string
	// Previous is the version that is installed now, empty if none.
	Previous string

	source string
}

// Record is what installing a plugin leaves written down.
type Record struct {
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	InstalledAt time.Time `json:"installed_at"`
	Files       []string  `json:"files"`
}

// InstallDir is where this user installs the programs of plugins.
func (l Locations) InstallDir() string {
	if l.UserDir == "" {
		return SystemDir
	}
	return l.UserDir
}

func (l Locations) configPath() string { return filepath.Join(l.ConfigDir, "daemon.yaml") }

func (l Locations) record(name string) string { return filepath.Join(l.RegistryDir, name+".json") }

// Installed reads what `install` wrote down for a plugin.
func (l Locations) Installed(name string) (Record, bool) {
	if !ValidName(name) {
		return Record{}, false
	}
	data, err := os.ReadFile(l.record(name))
	if err != nil {
		return Record{}, false
	}
	var r Record
	if json.Unmarshal(data, &r) != nil || r.Name != name {
		return Record{}, false
	}
	return r, true
}

// Prepare reads the package at source (a directory, or a .tar.gz) and says what installing it would do. Nothing is
// changed. The returned function removes what was unpacked to read it; call it when done with the plan.
func (l Locations) Prepare(source string) (Plan, func(), error) {
	noop := func() {}
	dir := source
	cleanup := noop

	info, err := os.Stat(source)
	if err != nil {
		return Plan{}, noop, err
	}
	if !info.IsDir() {
		tmp, err := os.MkdirTemp("", "dym-plugin-")
		if err != nil {
			return Plan{}, noop, err
		}
		cleanup = func() { _ = os.RemoveAll(tmp) }
		if dir, err = unpack(source, tmp); err != nil {
			cleanup()
			return Plan{}, noop, err
		}
	}

	plan, err := l.plan(dir)
	if err != nil {
		cleanup()
		return Plan{}, noop, err
	}
	return plan, cleanup, nil
}

func (l Locations) plan(dir string) (Plan, error) {
	m, err := ReadManifest(dir)
	if err != nil {
		return Plan{}, err
	}
	if err := packageFile(dir, m.Program); err != nil {
		return Plan{}, err
	}
	p := Plan{
		Manifest: m,
		Program:  filepath.Join(l.InstallDir(), Prefix+m.Name),
		Registry: l.record(m.Name),
		source:   dir,
	}
	if previous, ok := l.Installed(m.Name); ok {
		p.Previous = previous.Version
	}

	if m.Daemon != "" {
		if err := packageFile(dir, m.Daemon); err != nil {
			return Plan{}, err
		}
		fragment, err := daemon.CheckFragment(l.configPath(), m.Name, filepath.Join(dir, m.Daemon))
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", m.Daemon, err)
		}
		p.Fragment = filepath.Join(daemon.FragmentDir(l.configPath()), m.Name+".yaml")
		describe(&p, fragment.Config)
	}

	if m.Sudoers != "" {
		if l.SudoersDir == "" {
			return Plan{}, errors.New("the package has lines for sudoers, and only root can install those")
		}
		if err := packageFile(dir, m.Sudoers); err != nil {
			return Plan{}, err
		}
		lines, err := sudoersLines(filepath.Join(dir, m.Sudoers))
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", m.Sudoers, err)
		}
		p.Sudoers = filepath.Join(l.SudoersDir, "dym-"+m.Name)
		p.SudoersLines = lines
	}

	for _, dest := range p.directories() {
		if err := canWrite(dest); err != nil {
			return Plan{}, err
		}
	}
	return p, nil
}

// describe lists what a fragment allows, for the person who has to say yes.
func describe(p *Plan, c daemon.Config) {
	p.Actions = c.ActionNames()
	for _, name := range p.Actions {
		if c.Actions[name].Privileged {
			p.Privileged = append(p.Privileged, name)
		}
	}
	for manager, names := range c.Services {
		for _, name := range names {
			p.Services = append(p.Services, manager+" "+name)
		}
	}
	sort.Strings(p.Services)
	p.Logs = append(append([]string{}, c.Logs.Files...), c.Logs.Units...)
}

// directories are the places that a plan writes in.
func (p Plan) directories() []string {
	dirs := []string{filepath.Dir(p.Program), filepath.Dir(p.Registry)}
	if p.Fragment != "" {
		dirs = append(dirs, filepath.Dir(p.Fragment))
	}
	if p.Sudoers != "" {
		dirs = append(dirs, filepath.Dir(p.Sudoers))
	}
	return dirs
}

// Files are the files that the plan puts in place.
func (p Plan) Files() []string {
	files := []string{p.Program}
	if p.Fragment != "" {
		files = append(files, p.Fragment)
	}
	if p.Sudoers != "" {
		files = append(files, p.Sudoers)
	}
	return files
}

// packageFile checks that a file named by the manifest is a regular file inside the package, not a link.
func packageFile(dir, name string) error {
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return fmt.Errorf("the package has no %s", name)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > maxPackageFile {
		return fmt.Errorf("%s is larger than %d bytes", name, maxPackageFile)
	}
	return nil
}

// sudoersLines reads the lines that are rules (not comments, not empty).
func sudoersLines(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if len(data) > maxSudoers {
		return nil, fmt.Errorf("it is larger than %d bytes", maxSudoers)
	}
	if strings.ContainsRune(string(data), 0) {
		return nil, errors.New("it has a NUL byte")
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil, errors.New("it has no rules")
	}
	return lines, nil
}

// canWrite says whether a file can be made in dir, or in the nearest directory above it that exists (the one that
// would be asked to create it).
func canWrite(dir string) error {
	probe := dir
	for {
		info, err := os.Stat(probe)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", probe)
			}
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return fmt.Errorf("cannot find where to write %s", dir)
		}
		probe = parent
	}
	file, err := os.CreateTemp(probe, ".dym-write-test-")
	if err != nil {
		return fmt.Errorf("no permission to write in %s", probe)
	}
	name := file.Name()
	_ = file.Close()
	_ = os.Remove(name)
	return nil
}

// Install puts the files of the plan in place. Everything that can fail for a reason of the files themselves is done
// first, on temporary files in their final directory (the sudoers is checked with visudo before it exists with its
// name); only then are they renamed, one by one, and written down. If a rename fails, what this call put in place is
// removed; a version that was installed before is not restored.
func (l Locations) Install(p Plan, visudo func(path string) error) error {
	for _, dir := range p.directories() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	var files []stagedFile
	cleanup := func() {
		for _, f := range files {
			_ = os.Remove(f.temp)
		}
	}

	add := func(from, to string, mode os.FileMode) error {
		temp, err := copyTemp(from, to, mode)
		if err != nil {
			return err
		}
		files = append(files, stagedFile{temp: temp, dest: to})
		return nil
	}

	if err := add(filepath.Join(p.source, p.Manifest.Program), p.Program, 0o755); err != nil {
		cleanup()
		return err
	}
	if p.Fragment != "" {
		if err := add(filepath.Join(p.source, p.Manifest.Daemon), p.Fragment, 0o644); err != nil {
			cleanup()
			return err
		}
	}
	if p.Sudoers != "" {
		if err := add(filepath.Join(p.source, p.Manifest.Sudoers), p.Sudoers, 0o440); err != nil {
			cleanup()
			return err
		}
		if err := visudo(files[len(files)-1].temp); err != nil {
			cleanup()
			return fmt.Errorf("sudoers: %w", err)
		}
	}

	// The sudoers first and the program last: nothing allows what is not there yet.
	var placed []string
	for i := len(files) - 1; i >= 0; i-- {
		if err := os.Rename(files[i].temp, files[i].dest); err != nil {
			cleanup()
			for _, done := range placed {
				_ = os.Remove(done)
			}
			return err
		}
		placed = append(placed, files[i].dest)
	}

	record := Record{Name: p.Manifest.Name, Version: p.Manifest.Version, InstalledAt: time.Now().UTC().Truncate(time.Second), Files: p.Files()}
	data, _ := json.MarshalIndent(record, "", "  ")
	temp, err := writeTemp(p.Registry, data, 0o644)
	if err == nil {
		err = os.Rename(temp, p.Registry)
	}
	if err != nil {
		for _, done := range placed {
			_ = os.Remove(done)
		}
		return fmt.Errorf("cannot write down the installation: %w", err)
	}
	return nil
}

// stagedFile is a file written next to where it goes, waiting for its turn to be renamed.
type stagedFile struct{ temp, dest string }

func copyTemp(from, dest string, mode os.FileMode) (string, error) {
	in, err := os.Open(from)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dest), ".dym-install-")
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, io.LimitReader(in, maxPackageFile+1)); err != nil {
		_ = out.Close()
		_ = os.Remove(out.Name())
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	if err := os.Chmod(out.Name(), mode); err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func writeTemp(dest string, data []byte, mode os.FileMode) (string, error) {
	out, err := os.CreateTemp(filepath.Dir(dest), ".dym-install-")
	if err != nil {
		return "", err
	}
	if _, err := out.Write(data); err != nil {
		_ = out.Close()
		_ = os.Remove(out.Name())
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(out.Name())
		return "", err
	}
	return out.Name(), os.Chmod(out.Name(), mode)
}

// Removal is what removing a plugin would take away.
type Removal struct {
	Name    string
	Version string
	Files   []string
	Record  string
}

// PrepareRemoval says what `remove` would delete. Only a plugin that `install` put there can be removed, and only the
// files that it would have put: they come from the name, never from what the record says, so a changed record cannot
// make dym delete something else.
func (l Locations) PrepareRemoval(name string) (Removal, error) {
	if !ValidName(name) {
		return Removal{}, fmt.Errorf("%q is not a valid plugin name", name)
	}
	record, ok := l.Installed(name)
	if !ok {
		return Removal{}, fmt.Errorf("%s was not installed with `dym plugin install` by this user", name)
	}
	r := Removal{Name: name, Version: record.Version, Record: l.record(name)}
	candidates := []string{
		filepath.Join(l.InstallDir(), Prefix+name),
		filepath.Join(daemon.FragmentDir(l.configPath()), name+".yaml"),
	}
	if l.SudoersDir != "" {
		candidates = append(candidates, filepath.Join(l.SudoersDir, "dym-"+name))
	}
	for _, file := range candidates {
		if _, err := os.Lstat(file); err == nil {
			r.Files = append(r.Files, file)
		}
	}
	for _, dir := range append(dirsOf(r.Files), filepath.Dir(r.Record)) {
		if err := canWrite(dir); err != nil {
			return Removal{}, err
		}
	}
	return r, nil
}

func dirsOf(files []string) []string {
	var dirs []string
	for _, f := range files {
		dirs = append(dirs, filepath.Dir(f))
	}
	return dirs
}

// Remove deletes what PrepareRemoval listed, and the record last.
func (l Locations) Remove(r Removal) error {
	for _, file := range r.Files {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Remove(r.Record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// unpack extracts a .tar.gz into dir and returns the directory that has the manifest: dir itself, or the only directory
// in it. Only regular files and directories are taken, with names that stay inside, and within a size limit.
func unpack(archive, dir string) (string, error) {
	file, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", fmt.Errorf("%s is not a .tar.gz: %w", archive, err)
	}
	defer gz.Close()

	reader := tar.NewReader(gz)
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		name := filepath.Clean(header.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("%q is outside the package", header.Name)
		}
		target := filepath.Join(dir, name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			total += header.Size
			if header.Size > maxPackageFile || total > maxPackageSize {
				return "", errors.New("the package is too large")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(out, io.LimitReader(reader, header.Size))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("%q: only files and directories are allowed in a package", header.Name)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err == nil {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(dir, entries[0].Name()), nil
	}
	return "", fmt.Errorf("the package has no %s", ManifestFile)
}
