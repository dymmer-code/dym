package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dymmer-code/dym/internal/plugin"
)

const testSecret = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"

// pluginHome gives locations in a scratch directory (a user, not root) with one directory of plugins.
func pluginHome(t *testing.T) plugin.Locations {
	t.Helper()
	root := t.TempDir()
	libexec := filepath.Join(root, "libexec")
	if err := os.MkdirAll(libexec, 0o755); err != nil {
		t.Fatal(err)
	}
	return plugin.Locations{
		Dirs:        []string{libexec},
		UserDir:     libexec,
		ConfigDir:   filepath.Join(root, "config"),
		RegistryDir: filepath.Join(root, "registry"),
		SecretDir:   root,
		Euid:        os.Geteuid(),
	}
}

func installProgram(t *testing.T, l plugin.Locations, name string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(l.UserDir, plugin.Prefix+name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

type ran struct {
	path string
	argv []string
	env  []string
}

func spyDeps(l plugin.Locations, got *[]ran) Dependencies {
	return Dependencies{
		Plugins: &l,
		Environ: func() []string { return []string{"PATH=/bin", "DYMMER_TOKEN=old"} },
		ExecPlugin: func(path string, argv, env []string) error {
			*got = append(*got, ran{path, argv, env})
			return nil
		},
	}
}

func TestRunPluginRunsTheProgramWithItsArguments(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "mailserver", 0o755)
	var got []ran

	handled, err := RunPlugin(spyDeps(l, &got), []string{"mailserver", "docker", "--flag", "x"})
	if !handled || err != nil {
		t.Fatalf("handled %v, err %v", handled, err)
	}
	if len(got) != 1 || got[0].path != filepath.Join(l.UserDir, "dym-mailserver") {
		t.Fatalf("ran %+v", got)
	}
	if strings.Join(got[0].argv[1:], " ") != "docker --flag x" || got[0].argv[0] != got[0].path {
		t.Fatalf("argv %v", got[0].argv)
	}
}

func TestRunPluginGivesTheSecretOfTheProfileAndOnlyThat(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "mailserver", 0o755)
	if err := os.WriteFile(l.SecretFile("mail"), []byte(testSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []ran

	if _, err := RunPlugin(spyDeps(l, &got), []string{"mailserver"}); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(got[0].env, "\n")
	if !strings.Contains(env, "DYMMER_TOKEN="+testSecret) || strings.Contains(env, "DYMMER_TOKEN=old") {
		t.Fatalf("env: %s", env)
	}
	if !strings.Contains(env, "DYM_PLUGIN=mailserver") {
		t.Fatalf("the plugin has to know its name: %s", env)
	}
}

func TestAPluginIsGivenOnlyTheSecretOfItsOwnProfile(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "webserver", 0o755)
	installProgram(t, l, "agent", 0o755)
	if err := os.WriteFile(l.SecretFile("mail"), []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []ran

	for _, name := range []string{"webserver", "agent"} {
		if _, err := RunPlugin(spyDeps(l, &got), []string{name}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range got {
		if strings.Contains(strings.Join(r.env, "\n"), testSecret) {
			t.Fatalf("%s was given the secret of the mail server", filepath.Base(r.path))
		}
	}
}

func TestRunPluginStopsBeforeRunningWhenTheSecretIsNotSafe(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "mailserver", 0o755)
	if err := os.WriteFile(l.SecretFile("mail"), []byte(testSecret), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []ran

	handled, err := RunPlugin(spyDeps(l, &got), []string{"mailserver"})
	if !handled || err == nil || len(got) != 0 {
		t.Fatalf("handled %v, err %v, ran %d", handled, err, len(got))
	}
}

func TestRunPluginWithoutSecretRunsWithoutIt(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "mailserver", 0o755)
	var got []ran

	if handled, err := RunPlugin(spyDeps(l, &got), []string{"mailserver"}); !handled || err != nil {
		t.Fatalf("handled %v, err %v", handled, err)
	}
	if !strings.Contains(strings.Join(got[0].env, "\n"), "DYMMER_TOKEN=old") {
		t.Fatal("without a secret of the host the token that was there is left alone")
	}
}

func TestRunPluginRefusesAnUnsafeProgramAndSaysWhy(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "mailserver", 0o775)
	var got []ran

	handled, err := RunPlugin(spyDeps(l, &got), []string{"mailserver"})
	if !handled || err == nil || !strings.Contains(err.Error(), "written by others") || len(got) != 0 {
		t.Fatalf("handled %v, err %v, ran %d", handled, err, len(got))
	}
}

func TestACommandOfDymIsNeverTakenByAPlugin(t *testing.T) {
	l := pluginHome(t)
	for _, name := range []string{"domain", "daemon", "plugin", "auth"} {
		installProgram(t, l, name, 0o755)
	}
	var got []ran

	for _, args := range [][]string{{"domain", "list"}, {"daemon"}, {"plugin", "list"}, {"auth", "login"}, {"help"}, {"completion", "bash"}, {"--version"}, {}} {
		if handled, err := RunPlugin(spyDeps(l, &got), args); handled || err != nil {
			t.Errorf("%v: handled %v, err %v", args, handled, err)
		}
	}
	if len(got) != 0 {
		t.Fatalf("no plugin should have run: %+v", got)
	}
}

func TestANameThatIsNotAPluginIsLeftToTheCommandLine(t *testing.T) {
	l := pluginHome(t)
	var got []ran

	for _, name := range []string{"nothing", "../x", "Mail", "a/b"} {
		if handled, err := RunPlugin(spyDeps(l, &got), []string{name}); handled || err != nil {
			t.Errorf("%q: handled %v, err %v", name, handled, err)
		}
	}
}

func TestAProgramInThePathIsNotAPlugin(t *testing.T) {
	l := pluginHome(t)
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "dym-sneaky"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", elsewhere+string(os.PathListSeparator)+os.Getenv("PATH"))
	var got []ran

	if handled, _ := RunPlugin(spyDeps(l, &got), []string{"sneaky"}); handled || len(got) != 0 {
		t.Fatal("a program of the PATH must never run as a plugin")
	}
}

func TestRunPluginReturnsWhatTheExecSays(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "mailserver", 0o755)
	deps := spyDeps(l, new([]ran))
	deps.ExecPlugin = func(string, []string, []string) error { return errors.New("exec format error") }

	if handled, err := RunPlugin(deps, []string{"mailserver"}); !handled || err == nil {
		t.Fatalf("handled %v, err %v", handled, err)
	}
}

func writePackage(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files[plugin.ManifestFile] = manifest
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runPluginCommand(t *testing.T, deps Dependencies, args ...string) (string, error) {
	t.Helper()
	out := new(bytes.Buffer)
	deps.Out, deps.Err = out, out
	if deps.IsTerminal == nil {
		deps.IsTerminal = func() bool { return false }
	}
	command := NewRootCommand(deps)
	command.SetArgs(append([]string{"plugin"}, args...))
	err := command.Execute()
	return out.String(), err
}

const pluginManifest = "name: mailserver\nversion: 0.1.0\nprogram: dym-mailserver\ndaemon: mailserver.yaml\n"

func TestInstallShowsWhatChangesAndWaitsForTheAnswer(t *testing.T) {
	l := pluginHome(t)
	dir := writePackage(t, pluginManifest, map[string]string{
		"dym-mailserver":  "#!/bin/sh\n",
		"mailserver.yaml": "actions:\n  mail-sync:\n    command: [/usr/local/bin/mail-sync]\nlogs:\n  units: [postfix]\n",
	})
	asked := ""
	deps := Dependencies{
		Plugins:    &l,
		IsTerminal: func() bool { return true },
		Confirm:    func(prompt string) (bool, error) { asked = prompt; return false, nil },
	}

	out, err := runPluginCommand(t, deps, "install", dir)

	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("a no must cancel: %v", err)
	}
	for _, want := range []string{"Install mailserver 0.1.0", "dym-mailserver", "mailserver.yaml", "actions: mail-sync", "logs: postfix"} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan must say %q:\n%s", want, out)
		}
	}
	if asked == "" {
		t.Fatal("it must ask")
	}
	if _, err := os.Stat(filepath.Join(l.UserDir, "dym-mailserver")); err == nil {
		t.Fatal("nothing may be installed after a no")
	}
}

func TestInstallWithYesInstallsAndListShowsIt(t *testing.T) {
	l := pluginHome(t)
	dir := writePackage(t, pluginManifest, map[string]string{"dym-mailserver": "#!/bin/sh\n", "mailserver.yaml": "logs:\n  units: [postfix]\n"})
	deps := Dependencies{Plugins: &l}

	if _, err := runPluginCommand(t, deps, "install", "--yes", dir); err != nil {
		t.Fatal(err)
	}
	out, err := runPluginCommand(t, deps, "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "mailserver") || !strings.Contains(out, "0.1.0") || !strings.Contains(out, "ok") {
		t.Fatalf("list:\n%s", out)
	}
}

func TestInstallDoesNotChangeAnythingWithoutAnswerNorYes(t *testing.T) {
	l := pluginHome(t)
	dir := writePackage(t, pluginManifest, map[string]string{"dym-mailserver": "x", "mailserver.yaml": "logs:\n  units: [postfix]\n"})

	_, err := runPluginCommand(t, Dependencies{Plugins: &l}, "install", dir)

	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.UserDir, "dym-mailserver")); err == nil {
		t.Fatal("it was installed")
	}
}

func TestInstallDryRunOnlyShows(t *testing.T) {
	l := pluginHome(t)
	dir := writePackage(t, pluginManifest, map[string]string{"dym-mailserver": "x", "mailserver.yaml": "logs:\n  units: [postfix]\n"})

	out, err := runPluginCommand(t, Dependencies{Plugins: &l}, "install", "--dry-run", dir)

	if err != nil || !strings.Contains(out, "Install mailserver") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(l.UserDir, "dym-mailserver")); err == nil {
		t.Fatal("a dry run installed")
	}
}

func TestRemoveAsksAndRemoves(t *testing.T) {
	l := pluginHome(t)
	dir := writePackage(t, pluginManifest, map[string]string{"dym-mailserver": "x", "mailserver.yaml": "logs:\n  units: [postfix]\n"})
	deps := Dependencies{Plugins: &l}
	if _, err := runPluginCommand(t, deps, "install", "--yes", dir); err != nil {
		t.Fatal(err)
	}

	if _, err := runPluginCommand(t, deps, "remove", "mailserver"); err == nil {
		t.Fatal("without an answer it must not remove")
	}
	if out, err := runPluginCommand(t, deps, "remove", "--yes", "mailserver"); err != nil || !strings.Contains(out, "Removed mailserver") {
		t.Fatalf("got %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(l.UserDir, "dym-mailserver")); err == nil {
		t.Fatal("it is still there")
	}
	if _, err := runPluginCommand(t, deps, "remove", "--yes", "mailserver"); err == nil {
		t.Fatal("a plugin that is not installed cannot be removed")
	}
}

func TestListWithoutPluginsSaysSo(t *testing.T) {
	l := pluginHome(t)

	out, err := runPluginCommand(t, Dependencies{Plugins: &l}, "list")

	if err != nil || !strings.Contains(out, "No plugins installed") {
		t.Fatalf("got %v\n%s", err, out)
	}
}

func TestListSaysWhyAProgramWouldNotRun(t *testing.T) {
	l := pluginHome(t)
	installProgram(t, l, "loose", 0o777)

	out, err := runPluginCommand(t, Dependencies{Plugins: &l}, "list")

	if err != nil || !strings.Contains(out, "loose") || !strings.Contains(out, "refused") {
		t.Fatalf("got %v\n%s", err, out)
	}
}
