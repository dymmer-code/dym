package plugin

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installation makes the places of a user in a scratch directory and returns them with a function to build packages.
func installation(t *testing.T) Locations {
	t.Helper()
	root := t.TempDir()
	return Locations{
		Dirs:        []string{filepath.Join(root, "libexec")},
		UserDir:     filepath.Join(root, "libexec"),
		ConfigDir:   filepath.Join(root, "config"),
		RegistryDir: filepath.Join(root, "registry"),
		Euid:        os.Geteuid(),
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pkg writes a package in a directory: the manifest and the files it names.
func pkg(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, ManifestFile), manifest)
	for name, content := range files {
		write(t, filepath.Join(dir, name), content)
	}
	return dir
}

const basic = "name: mailserver\nversion: 0.1.0\nprogram: dym-mailserver\n"

func noVisudo(string) error { return nil }

func TestInstallPutsTheProgramAndWritesItDown(t *testing.T) {
	l := installation(t)
	dir := pkg(t, basic, map[string]string{"dym-mailserver": "#!/bin/sh\necho hi\n"})

	plan, done, err := l.Prepare(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}

	found, err := l.Find("mailserver")
	if err != nil {
		t.Fatalf("an installed plugin has to be a plugin that can be run: %v", err)
	}
	if info, _ := os.Stat(found.Path); info.Mode().Perm() != 0o755 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	record, ok := l.Installed("mailserver")
	if !ok || record.Version != "0.1.0" || len(record.Files) != 1 {
		t.Fatalf("record: %+v", record)
	}
}

func TestPrepareChangesNothing(t *testing.T) {
	l := installation(t)
	dir := pkg(t, basic, map[string]string{"dym-mailserver": "x"})

	_, done, err := l.Prepare(dir)
	if err != nil {
		t.Fatal(err)
	}
	done()
	for _, place := range []string{l.UserDir, l.ConfigDir, l.RegistryDir} {
		if _, err := os.Stat(place); err == nil {
			t.Fatalf("%s was made only by looking at the package", place)
		}
	}
}

func TestThePlanSaysWhatTheDaemonWillAllow(t *testing.T) {
	l := installation(t)
	write(t, filepath.Join(l.ConfigDir, "daemon.yaml"), "privilege: [sudo, -n]\n")
	dir := pkg(t, basic+"daemon: mailserver.yaml\n", map[string]string{
		"dym-mailserver":  "x",
		"mailserver.yaml": "services:\n  systemctl: [postfix]\nactions:\n  mail-sync:\n    command: [/usr/local/bin/mail-sync]\n    privileged: true\n  mail-status:\n    command: [/usr/local/bin/mail-status]\nlogs:\n  units: [postfix]\n",
	})

	plan, done, err := l.Prepare(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if strings.Join(plan.Actions, ",") != "mail-status,mail-sync" || strings.Join(plan.Privileged, ",") != "mail-sync" {
		t.Fatalf("actions: %v privileged: %v", plan.Actions, plan.Privileged)
	}
	if strings.Join(plan.Services, ",") != "systemctl postfix" || strings.Join(plan.Logs, ",") != "postfix" {
		t.Fatalf("services: %v logs: %v", plan.Services, plan.Logs)
	}
	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.ConfigDir, "daemon.d", "mailserver.yaml")); err != nil {
		t.Fatal("the fragment has to be in daemon.d")
	}
}

func TestAConflictIsFoundWhenInstallingNotWhenUsing(t *testing.T) {
	l := installation(t)
	write(t, filepath.Join(l.ConfigDir, "daemon.yaml"), "actions:\n  mail-sync:\n    command: [/bin/owner]\n")
	dir := pkg(t, basic+"daemon: m.yaml\n", map[string]string{
		"dym-mailserver": "x",
		"m.yaml":         "actions:\n  mail-sync:\n    command: [/bin/plugin]\n",
	})

	if _, _, err := l.Prepare(dir); err == nil || !strings.Contains(err.Error(), "already declared") {
		t.Fatalf("got %v", err)
	}
}

func TestAFragmentThatSetsThePrivilegeOrIsPrivilegedWithoutItIsRefused(t *testing.T) {
	l := installation(t)
	for name, fragment := range map[string]string{
		"sets privilege":  "privilege: [su, -c]\n",
		"no privilege":    "actions:\n  a:\n    command: [/bin/a]\n    privileged: true\n",
		"has a mistake":   "servises: {}\n",
		"invalid command": "actions:\n  a:\n    command: []\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := pkg(t, basic+"daemon: m.yaml\n", map[string]string{"dym-mailserver": "x", "m.yaml": fragment})
			if _, _, err := l.Prepare(dir); err == nil {
				t.Fatal("it must be refused before anything is installed")
			}
		})
	}
}

func TestReinstallingReplacesAndSaysWhatVersionWasThere(t *testing.T) {
	l := installation(t)
	first := pkg(t, basic, map[string]string{"dym-mailserver": "one"})
	plan, done, _ := l.Prepare(first)
	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}
	done()

	second := pkg(t, strings.Replace(basic, "0.1.0", "0.2.0", 1), map[string]string{"dym-mailserver": "two"})
	plan, done, err := l.Prepare(second)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if plan.Previous != "0.1.0" {
		t.Fatalf("previous: %q", plan.Previous)
	}
	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(plan.Program); string(data) != "two" {
		t.Fatalf("the program is %q", data)
	}
}

func TestSudoersIsCheckedBeforeItHasItsName(t *testing.T) {
	l := installation(t)
	l.SudoersDir = filepath.Join(t.TempDir(), "sudoers.d")
	dir := pkg(t, basic+"sudoers: m.sudoers\n", map[string]string{
		"dym-mailserver": "x",
		"m.sudoers":      "# for mail\nalice ALL=(root) NOPASSWD: /usr/bin/systemctl restart postfix\n",
	})
	plan, done, err := l.Prepare(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if len(plan.SudoersLines) != 1 || !strings.HasPrefix(plan.SudoersLines[0], "alice ALL") {
		t.Fatalf("lines: %v", plan.SudoersLines)
	}

	var checked string
	err = l.Install(plan, func(path string) error {
		checked = path
		if _, err := os.Stat(plan.Sudoers); err == nil {
			t.Error("the rule has its name before visudo said yes")
		}
		return errors.New("syntax error")
	})
	if err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("got %v", err)
	}
	if checked == "" {
		t.Fatal("visudo was not asked")
	}
	for _, file := range append(plan.Files(), plan.Registry) {
		if _, err := os.Stat(file); err == nil {
			t.Fatalf("%s was left behind by an installation that failed", file)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(plan.Program))
	for _, e := range entries {
		t.Fatalf("a temporary file was left: %s", e.Name())
	}

	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(plan.Sudoers); err != nil || info.Mode().Perm() != 0o440 {
		t.Fatalf("sudoers: %v %v", info, err)
	}
}

func TestOnlyRootInstallsSudoers(t *testing.T) {
	l := installation(t) // SudoersDir is empty
	dir := pkg(t, basic+"sudoers: m.sudoers\n", map[string]string{"dym-mailserver": "x", "m.sudoers": "alice ALL=(root) NOPASSWD: /bin/true\n"})

	if _, _, err := l.Prepare(dir); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("got %v", err)
	}
}

func TestWithoutPermissionNothingIsInstalledAndItIsSaid(t *testing.T) {
	l := installation(t)
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	l.UserDir = filepath.Join(locked, "libexec")
	dir := pkg(t, basic, map[string]string{"dym-mailserver": "x"})

	if _, _, err := l.Prepare(dir); err == nil || !strings.Contains(err.Error(), "no permission") {
		t.Fatalf("got %v", err)
	}
}

func TestAManifestThatNamesPathsIsRefused(t *testing.T) {
	l := installation(t)
	for _, manifest := range []string{
		"name: ../evil\nversion: 1\nprogram: x\n",
		"name: ok\nversion: 1\nprogram: ../x\n",
		"name: ok\nversion: 1\nprogram: sub/x\n",
		"name: ok\nversion: 1\nprogram: x\ndaemon: /etc/passwd\n",
		"name: ok\nversion: \nprogram: x\n",
		"name: ok\nversion: 1\n",
		"name: ok\nversion: 1\nprogram: x\nunknown: 1\n",
	} {
		dir := pkg(t, manifest, map[string]string{"x": "x"})
		if _, _, err := l.Prepare(dir); err == nil {
			t.Errorf("must be refused: %q", manifest)
		}
	}
}

func TestAFileOfThePackageThatIsALinkIsRefused(t *testing.T) {
	l := installation(t)
	dir := pkg(t, basic, nil)
	if err := os.Symlink("/bin/sh", filepath.Join(dir, "dym-mailserver")); err != nil {
		t.Skip("no symbolic links here")
	}

	if _, _, err := l.Prepare(dir); err == nil {
		t.Fatal("a link in the package must be refused")
	}
}

func targz(t *testing.T, entries []tar.Header, contents []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.tar.gz")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	w := tar.NewWriter(gz)
	for i, h := range entries {
		h.Size = int64(len(contents[i]))
		if h.Typeflag == tar.TypeDir {
			h.Size = 0
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = w.Write([]byte(contents[i]))
		}
	}
	_ = w.Close()
	_ = gz.Close()
	_ = file.Close()
	return path
}

func TestAnArchiveIsInstalledLikeADirectory(t *testing.T) {
	l := installation(t)
	archive := targz(t,
		[]tar.Header{
			{Name: "mailserver-0.1.0/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "mailserver-0.1.0/plugin.yaml", Typeflag: tar.TypeReg, Mode: 0o644},
			{Name: "mailserver-0.1.0/dym-mailserver", Typeflag: tar.TypeReg, Mode: 0o755},
		},
		[]string{"", basic, "#!/bin/sh\n"})

	plan, done, err := l.Prepare(archive)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}
	done()
	if _, err := l.Find("mailserver"); err != nil {
		t.Fatal(err)
	}
}

func TestAnArchiveCannotWriteOutsideItself(t *testing.T) {
	l := installation(t)
	for _, name := range []string{"../escape", "/etc/escape", "a/../../escape"} {
		archive := targz(t, []tar.Header{{Name: name, Typeflag: tar.TypeReg, Mode: 0o644}}, []string{"x"})
		if _, _, err := l.Prepare(archive); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestAnArchiveWithLinksOrDevicesIsRefused(t *testing.T) {
	l := installation(t)
	for _, kind := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeFifo} {
		archive := targz(t, []tar.Header{{Name: "x", Typeflag: kind, Linkname: "/etc/passwd", Mode: 0o644}}, []string{""})
		if _, _, err := l.Prepare(archive); err == nil {
			t.Errorf("type %c must be refused", kind)
		}
	}
}

func TestRemoveTakesAwayWhatInstallPutAndNothingElse(t *testing.T) {
	l := installation(t)
	dir := pkg(t, basic+"daemon: m.yaml\n", map[string]string{"dym-mailserver": "x", "m.yaml": "actions:\n  a:\n    command: [/bin/a]\n"})
	plan, done, _ := l.Prepare(dir)
	if err := l.Install(plan, noVisudo); err != nil {
		t.Fatal(err)
	}
	done()
	other := filepath.Join(l.UserDir, "dym-other")
	write(t, other, "keep")

	removal, err := l.PrepareRemoval("mailserver")
	if err != nil {
		t.Fatal(err)
	}
	if len(removal.Files) != 2 || removal.Version != "0.1.0" {
		t.Fatalf("removal: %+v", removal)
	}
	if err := l.Remove(removal); err != nil {
		t.Fatal(err)
	}
	for _, file := range append(plan.Files(), plan.Registry) {
		if _, err := os.Stat(file); err == nil {
			t.Fatalf("%s is still there", file)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("another plugin must be left alone")
	}
}

func TestRemoveDoesNotTrustWhatTheRecordSays(t *testing.T) {
	l := installation(t)
	victim := filepath.Join(t.TempDir(), "important")
	write(t, victim, "do not delete")
	write(t, l.record("mailserver"), `{"name":"mailserver","version":"1","files":["`+victim+`"]}`)

	removal, err := l.PrepareRemoval("mailserver")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Remove(removal); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatal("a file named by the record, and not by the name of the plugin, was deleted")
	}
}

func TestOnlyWhatInstallPutCanBeRemoved(t *testing.T) {
	l := installation(t)
	write(t, filepath.Join(l.UserDir, "dym-byhand"), "x")

	if _, err := l.PrepareRemoval("byhand"); err == nil {
		t.Fatal("a plugin that was put by hand is the owner's to remove")
	}
	if _, err := l.PrepareRemoval("../x"); err == nil {
		t.Fatal("a name that is not a name must be refused")
	}
}
