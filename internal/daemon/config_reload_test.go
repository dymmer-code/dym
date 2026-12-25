package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// The configuration is read for every operation, so what the owner changes is used without restarting the daemon.
func TestAChangedConfigurationIsUsedWithoutRestarting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.yaml")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := HostOpEnv("linux", path)

	write("actions:\n  first:\n    command: [/usr/bin/true]\n")
	if names, ok := declaredActions(env); !ok || len(names) != 1 || names[0] != "first" {
		t.Fatalf("declared %v %v", names, ok)
	}
	if r := RunOperation(env, "action.sh", []string{"second"}); r.Status != "FAIL" {
		t.Fatalf("an action not declared yet answered %+v", r)
	}

	write("actions:\n  second:\n    command: [/usr/bin/true]\n")
	if names, ok := declaredActions(env); !ok || len(names) != 1 || names[0] != "second" {
		t.Fatalf("declared %v %v", names, ok)
	}
	if r := RunOperation(env, "action.sh", []string{"second"}); r.Status != "OK" {
		t.Fatalf("the new action answered %+v", r)
	}
}
