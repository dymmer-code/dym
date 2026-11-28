package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// here makes locations in a scratch directory owned by who runs the test, with one directory of plugins.
func here(t *testing.T) (Locations, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "libexec")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return Locations{Dirs: []string{dir}, Euid: os.Geteuid()}, dir
}

func program(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, Prefix+name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidName(t *testing.T) {
	for _, name := range []string{"mailserver", "webserver", "a", "mail-server", "x1"} {
		if !ValidName(name) {
			t.Errorf("%q should be valid", name)
		}
	}
	for _, name := range []string{"", "Mail", "1mail", "-mail", "mail-", "a/b", "../x", "a b", "a;b", "a.b", strings.Repeat("a", 33)} {
		if ValidName(name) {
			t.Errorf("%q should not be valid", name)
		}
	}
}

func TestFindRunsOnlyWhatIsInTheDirectories(t *testing.T) {
	l, dir := here(t)
	want := program(t, dir, "mailserver", 0o755)

	got, err := l.Find("mailserver")
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != want || got.Name != "mailserver" {
		t.Fatalf("got %+v", got)
	}
	if _, err := l.Find("webserver"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a plugin that is not there: %v", err)
	}
}

func TestFindNeverUsesThePath(t *testing.T) {
	l, _ := here(t)
	other := t.TempDir()
	program(t, other, "elsewhere", 0o755)
	t.Setenv("PATH", other+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := l.Find("elsewhere"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a program in the PATH is not a plugin: %v", err)
	}
}

func TestFindRefusesWhatSomebodyElseCouldHaveChanged(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"group-writable file": func(t *testing.T, dir string) { program(t, dir, "p", 0o775) },
		"world-writable file": func(t *testing.T, dir string) { program(t, dir, "p", 0o757) },
		"not executable":      func(t *testing.T, dir string) { program(t, dir, "p", 0o644) },
		"world-writable directory": func(t *testing.T, dir string) {
			program(t, dir, "p", 0o755)
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"symbolic link": func(t *testing.T, dir string) {
			target := program(t, t.TempDir(), "real", 0o755)
			if err := os.Symlink(target, filepath.Join(dir, Prefix+"p")); err != nil {
				t.Skip("no symbolic links here")
			}
		},
		"directory instead of file": func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, Prefix+"p"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			l, dir := here(t)
			setup(t, dir)

			_, err := l.Find("p")
			if err == nil || errors.Is(err, ErrNotFound) {
				t.Fatalf("it must be refused with a reason, got %v", err)
			}
		})
	}
}

func TestAnUnsafeProgramIsNotSkippedToRunAnotherOneFurtherOn(t *testing.T) {
	first, dirA := here(t)
	_, dirB := here(t)
	program(t, dirA, "p", 0o775)
	program(t, dirB, "p", 0o755)
	first.Dirs = []string{dirA, dirB}

	if _, err := first.Find("p"); err == nil {
		t.Fatal("the first one is the one that would run, and it is not safe")
	}
}

func TestFindRefusesNamesThatAreNotNames(t *testing.T) {
	l, _ := here(t)
	for _, name := range []string{"../etc/passwd", "a/b", "", "-x", "A"} {
		if _, err := l.Find(name); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestListShowsTheNamesInOrderAndTheFirstDirectoryWins(t *testing.T) {
	l, dirA := here(t)
	_, dirB := here(t)
	l.Dirs = []string{dirA, dirB}
	program(t, dirA, "zeta", 0o755)
	program(t, dirB, "alpha", 0o755)
	program(t, dirB, "zeta", 0o755)
	if err := os.WriteFile(filepath.Join(dirA, "not-a-plugin"), nil, 0o755); err != nil {
		t.Fatal(err)
	}

	plugins := l.List()
	if len(plugins) != 2 || plugins[0].Name != "alpha" || plugins[1].Name != "zeta" || plugins[1].Dir != dirA {
		t.Fatalf("got %+v", plugins)
	}
}

const secret = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ" // 43 characters

func withSecret(t *testing.T, content string, mode os.FileMode) Locations {
	t.Helper()
	l, _ := here(t)
	l.SecretDir = t.TempDir()
	if err := os.WriteFile(l.SecretFile("mail"), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(l.SecretFile("mail"), mode); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestSecretIsReadOnlyIfItIsWhatIsExpected(t *testing.T) {
	got, err := withSecret(t, secret+"\n", 0o600).Secret("mail")
	if err != nil || got != secret {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSecretRefusesAnythingElse(t *testing.T) {
	cases := map[string]Locations{
		"readable by others": withSecret(t, secret, 0o644),
		"readable by group":  withSecret(t, secret, 0o640),
		"wrong form":         withSecret(t, "short", 0o600),
		"with spaces inside": withSecret(t, strings.Repeat("a b", 15), 0o600),
		"too long":           withSecret(t, secret+secret+secret, 0o600),
	}
	for name, l := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := l.Secret("mail")
			if err == nil || errors.Is(err, ErrNoSecret) || got != "" {
				t.Fatalf("it must be refused: %q, %v", got, err)
			}
		})
	}
}

func TestSecretIsNotReadThroughALink(t *testing.T) {
	l := withSecret(t, secret, 0o600)
	real := l.SecretFile("mail") + ".real"
	if err := os.Rename(l.SecretFile("mail"), real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, l.SecretFile("mail")); err != nil {
		t.Skip("no symbolic links here")
	}

	if _, err := l.Secret("mail"); err == nil || errors.Is(err, ErrNoSecret) {
		t.Fatalf("a substituted credential must not be followed: %v", err)
	}
}

func TestEachKindHasItsOwnSecret(t *testing.T) {
	l := withSecret(t, secret, 0o600)

	if _, err := l.Secret("web"); !errors.Is(err, ErrNoSecret) {
		t.Fatalf("the secret of the mail server is not the one of the web server: %v", err)
	}
	if SecretKinds["mailserver"] != "mail" || SecretKinds["webserver"] != "web" {
		t.Fatalf("kinds: %v", SecretKinds)
	}
}

func TestNoSecretIsNotAnError(t *testing.T) {
	l, _ := here(t)
	l.SecretDir = t.TempDir()

	if _, err := l.Secret("mail"); !errors.Is(err, ErrNoSecret) {
		t.Fatalf("got %v", err)
	}
}

func TestEnvGivesThePluginTheSecretAndNothingToStoreIt(t *testing.T) {
	env := Env([]string{"PATH=/bin", "DYMMER_TOKEN=old", "DYM_PLUGIN=spoofed", "HOME=/h"}, "mailserver", "/usr/bin/dym", secret)

	got := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if _, twice := got[key]; twice {
			t.Fatalf("%s is twice", key)
		}
		got[key] = value
	}
	if got["DYMMER_TOKEN"] != secret || got["DYM_PLUGIN"] != "mailserver" || got["DYM_BIN"] != "/usr/bin/dym" || got["PATH"] != "/bin" {
		t.Fatalf("got %v", got)
	}
}

func TestEnvWithoutSecretKeepsTheTokenThatWasThere(t *testing.T) {
	env := Env([]string{"DYMMER_TOKEN=mine"}, "p", "", "")

	if strings.Join(env, " ") != "DYMMER_TOKEN=mine DYM_PLUGIN=p" {
		t.Fatalf("got %v", env)
	}
}
