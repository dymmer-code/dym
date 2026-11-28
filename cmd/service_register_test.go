package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dymmer-code/dym/internal/daemon"
	"github.com/dymmer-code/dym/internal/plugin"
)

var profileSecret = strings.Repeat("b", 43)

// pairedHost writes the state of a paired host and returns its path.
func pairedHost(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := daemon.SaveState(path, daemon.State{HostID: "host-1", Secret: "dymd_SECRET"}); err != nil {
		t.Fatal(err)
	}
	return path
}

func registerCommand(t *testing.T, deps Dependencies, args ...string) (string, error) {
	t.Helper()
	out := new(bytes.Buffer)
	deps.Out, deps.Err = out, out
	deps.Env = func(key string) string {
		if key == "DYMMER_TOKEN" {
			return "a-token"
		}
		return ""
	}
	if deps.IsTerminal == nil {
		deps.IsTerminal = func() bool { return false }
	}
	command := NewRootCommand(deps)
	command.SetArgs(append([]string{"host"}, args...))
	err := command.Execute()
	return out.String(), err
}

func TestHostRegisterWritesTheSecretOfThatKindWhereItsPluginReadsIt(t *testing.T) {
	for kind, pluginName := range map[string]string{"mail": "mailserver", "web": "webserver"} {
		t.Run(kind, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/hosts/"+kind {
					t.Errorf("path %s", r.URL.Path)
				}
				if r.Header.Get("X-Dym-Host") != "host-1" || r.Header.Get("X-Dym-Secret") != "dymd_SECRET" || r.Header.Get("Authorization") != "Bearer a-token" {
					t.Error("the proof is missing")
				}
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				if body["hostname"] != kind+".example.com" {
					t.Errorf("body %v", body)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "s-" + kind, "hostname": body["hostname"], "secret": profileSecret})
			}))
			defer server.Close()
			l := pluginHome(t)
			deps := Dependencies{Plugins: &l}

			out, err := registerCommand(t, deps, kind, "register", "--server", server.URL, "--state", pairedHost(t), "--hostname", kind+".example.com")

			if err != nil || !strings.Contains(out, "Registered "+kind+".example.com") {
				t.Fatalf("got %v\n%s", err, out)
			}
			// What the command wrote is exactly what the plugin of that kind reads.
			got, err := l.Secret(plugin.SecretKinds[pluginName])
			if err != nil || got != profileSecret {
				t.Fatalf("the plugin %s reads %q, %v", pluginName, got, err)
			}
			other := map[string]string{"mail": "web", "web": "mail"}[kind]
			if _, err := l.Secret(other); err == nil {
				t.Fatalf("the secret of %s must not be there", other)
			}
		})
	}
}

func TestHostRegisterAsksForNothingWhenTheHostIsNotPaired(t *testing.T) {
	asked := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer server.Close()
	l := pluginHome(t)

	_, err := registerCommand(t, Dependencies{Plugins: &l}, "mail", "register", "--server", server.URL, "--state", filepath.Join(t.TempDir(), "none.json"), "--hostname", "m.example.com")

	if err == nil || asked {
		t.Fatalf("got %v, asked %v", err, asked)
	}
}

func TestHostRegisterTakesTheHostnameOfTheHostWhenNoneIsGiven(t *testing.T) {
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = body["hostname"]
		_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "s", "hostname": sent, "secret": profileSecret})
	}))
	defer server.Close()
	l := pluginHome(t)
	deps := Dependencies{Plugins: &l, Inventory: func() daemon.Inventory { return daemon.Inventory{Hostname: "box.example.com"} }}

	if _, err := registerCommand(t, deps, "web", "register", "--server", server.URL, "--state", pairedHost(t)); err != nil {
		t.Fatal(err)
	}
	if sent != "box.example.com" {
		t.Fatalf("sent %q", sent)
	}
	if _, err := os.Stat(l.SecretFile("web")); err != nil {
		t.Fatal(err)
	}
}

func TestHostRegisterSaysWhenTheServerHasToWaitForARight(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "s", "hostname": "m.example.com", "secret": profileSecret, "enabled": enabled})
		}))
		l := pluginHome(t)

		out, err := registerCommand(t, Dependencies{Plugins: &l}, "mail", "register", "--server", server.URL, "--state", pairedHost(t), "--hostname", "m.example.com")
		server.Close()

		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out, "waiting for a right"); got == enabled {
			t.Errorf("enabled %v: the notice is %v\n%s", enabled, got, out)
		}
		if _, err := os.Stat(l.SecretFile("mail")); err != nil {
			t.Errorf("enabled %v: the secret has to be kept either way: %v", enabled, err)
		}
	}
}
