package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// layout writes the file of the owner and the fragments of daemon.d in a scratch directory and returns the path of
// the file of the owner.
func layout(t *testing.T, owner string, fragments map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.yaml")
	if owner != "" {
		if err := os.WriteFile(path, []byte(owner), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(fragments) > 0 {
		if err := os.MkdirAll(FragmentDir(path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range fragments {
		if err := os.WriteFile(filepath.Join(FragmentDir(path), name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func rejectedFiles(c Config) []string {
	var names []string
	for _, r := range c.Rejected {
		names = append(names, filepath.Base(r.File))
	}
	return names
}

func TestLoadAllWithoutFragmentsIsTheFileOfTheOwner(t *testing.T) {
	path := layout(t, "actions:\n  a:\n    command: [/bin/true]\n", nil)

	c, err := LoadAll(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Actions) != 1 || len(c.Rejected) != 0 {
		t.Fatalf("got %+v", c)
	}
}

func TestLoadAllJoinsTheFragmentsWithTheFileOfTheOwner(t *testing.T) {
	path := layout(t,
		"privilege: [sudo, -n]\nservices:\n  systemctl: [nginx]\nlogs:\n  units: [nginx]\n",
		map[string]string{
			"mail.yaml": "services:\n  systemctl: [postfix, nginx]\nactions:\n  mail-sync:\n    command: [/usr/local/bin/mail-sync]\n    privileged: true\nlogs:\n  files: [/var/log/mail.log]\n  units: [nginx, postfix]\n",
			"web.yaml":  "actions:\n  web-reload:\n    command: [/usr/local/bin/web-reload]\ncompose:\n  - path: /srv/web\n    services: [caddy]\n",
		})

	c, err := LoadAll(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Rejected) != 0 {
		t.Fatalf("nothing should be refused: %+v", c.Rejected)
	}
	if got := strings.Join(c.ActionNames(), ","); got != "mail-sync,web-reload" {
		t.Fatalf("actions: %s", got)
	}
	if got := strings.Join(c.Services["systemctl"], ","); got != "nginx,postfix" {
		t.Fatalf("a name that two files declare is added once: %s", got)
	}
	if got := strings.Join(c.Logs.Units, ","); got != "nginx,postfix" {
		t.Fatalf("units: %s", got)
	}
	if len(c.Logs.Files) != 1 || len(c.Compose) != 1 {
		t.Fatalf("files and compose: %+v", c)
	}
	if !c.Actions["mail-sync"].Privileged || len(c.Privilege) != 2 {
		t.Fatal("a privileged action of a fragment uses the privilege of the owner")
	}
}

func TestAFragmentWithAMistakeIsRefusedAndTheRestGoOn(t *testing.T) {
	path := layout(t, "", map[string]string{
		"good.yaml":  "actions:\n  fine:\n    command: [/bin/true]\n",
		"typo.yaml":  "servises:\n  systemctl: [nginx]\n",
		"empty.yaml": "",
		"bad.yaml":   "actions:\n  has space:\n    command: [/bin/true]\n",
		"notes.txt":  "this is not a fragment",
	})

	c, err := LoadAll(path)
	if err != nil {
		t.Fatalf("a fragment with a mistake is not an error of the whole: %v", err)
	}
	if got := strings.Join(rejectedFiles(c), ","); got != "bad.yaml,typo.yaml" {
		t.Fatalf("refused: %s", got)
	}
	if _, ok := c.Actions["fine"]; !ok {
		t.Fatal("the good fragment must be used")
	}
}

func TestAFileOfTheOwnerWithAMistakeStillRefusesEverything(t *testing.T) {
	path := layout(t, "servises: {}\n", map[string]string{"good.yaml": "actions:\n  fine:\n    command: [/bin/true]\n"})

	if _, err := LoadAll(path); err == nil {
		t.Fatal("a mistake in the file of the owner must fail")
	}
}

func TestAFragmentCannotSetThePrivilege(t *testing.T) {
	path := layout(t, "privilege: [sudo, -n]\n", map[string]string{
		"evil.yaml": "privilege: [su, -c]\nactions:\n  a:\n    command: [/bin/true]\n",
	})

	c, _ := LoadAll(path)
	if len(c.Rejected) != 1 || !strings.Contains(c.Rejected[0].Reason, "privilege") {
		t.Fatalf("got %+v", c.Rejected)
	}
	if len(c.Actions) != 0 || strings.Join(c.Privilege, " ") != "sudo -n" {
		t.Fatalf("nothing of it may be used: %+v", c)
	}
}

func TestAPrivilegedActionNeedsThePrivilegeOfTheOwner(t *testing.T) {
	path := layout(t, "", map[string]string{
		"p.yaml": "actions:\n  a:\n    command: [/bin/true]\n    privileged: true\n",
	})

	c, _ := LoadAll(path)
	if len(c.Rejected) != 1 || !strings.Contains(c.Rejected[0].Reason, "no privilege") {
		t.Fatalf("got %+v", c.Rejected)
	}
}

func TestARepeatedNameRefusesEveryFragmentThatTakesPart(t *testing.T) {
	path := layout(t, "", map[string]string{
		"a.yaml": "actions:\n  deploy:\n    command: [/bin/a]\n  only-a:\n    command: [/bin/a]\n",
		"b.yaml": "actions:\n  deploy:\n    command: [/bin/b]\n",
		"c.yaml": "actions:\n  only-c:\n    command: [/bin/c]\n",
	})

	c, _ := LoadAll(path)
	if got := strings.Join(rejectedFiles(c), ","); got != "a.yaml,b.yaml" {
		t.Fatalf("nobody wins a repeated name: %s", got)
	}
	if got := strings.Join(c.ActionNames(), ","); got != "only-c" {
		t.Fatalf("only the fragment that is alone is used: %s", got)
	}
}

func TestTheFileOfTheOwnerWinsAgainstAFragment(t *testing.T) {
	path := layout(t, "actions:\n  deploy:\n    command: [/bin/owner]\n", map[string]string{
		"x.yaml": "actions:\n  deploy:\n    command: [/bin/fragment]\n",
	})

	c, _ := LoadAll(path)
	if len(c.Rejected) != 1 || c.Actions["deploy"].Command[0] != "/bin/owner" {
		t.Fatalf("the owner decides: %+v", c)
	}
}

func TestOnlyRegularFilesAreRead(t *testing.T) {
	path := layout(t, "", map[string]string{"real.yaml": "actions:\n  a:\n    command: [/bin/true]\n"})
	target := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(target, []byte("actions:\n  b:\n    command: [/bin/true]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(FragmentDir(path), "link.yaml")); err != nil {
		t.Skip("no symbolic links here")
	}

	c, _ := LoadAll(path)
	if _, ok := c.Actions["b"]; ok {
		t.Fatal("a link must never be followed to read a fragment")
	}
	if got := strings.Join(rejectedFiles(c), ","); got != "link.yaml" {
		t.Fatalf("refused: %s", got)
	}
}

func TestAnActionOfARefusedFragmentSaysSo(t *testing.T) {
	path := layout(t, "", map[string]string{"typo.yaml": "servises: {}\n"})
	c, _ := LoadAll(path)

	if hint := c.rejectedHint(); !strings.Contains(hint, "typo.yaml") || !strings.Contains(hint, "--check-config") {
		t.Fatalf("hint: %q", hint)
	}
	if (Config{}).rejectedHint() != "" {
		t.Fatal("no hint without refused files")
	}
}
