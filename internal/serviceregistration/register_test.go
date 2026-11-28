package serviceregistration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var secret = strings.Repeat("a", 43)

func options(server, dir string) Options {
	return Options{
		Kind: Mail, Server: server, HostID: "host", HostSecret: "host-secret", Token: "permit",
		Hostname: "mail.example.com", Name: "my server", SecretFile: filepath.Join(dir, "etc", "profile-secret-mail"),
	}
}

func TestRegisterSendsTheProofAndKeepsTheSecretWithMode0600(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/hosts/mail" || r.Method != http.MethodPost {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer permit" || r.Header.Get("X-Dym-Host") != "host" || r.Header.Get("X-Dym-Secret") != "host-secret" {
			t.Error("the proof is missing")
		}
		if r.Header.Get("X-Dym-Service-Secret") != "" {
			t.Error("there was no secret to prove a retry with")
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["hostname"] != "mail.example.com" || body["name"] != "my server" {
			t.Errorf("body: %v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "s1", "hostname": "mail.example.com", "secret": secret})
	}))
	defer server.Close()
	o := options(server.URL, dir)

	result, err := Register(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if result.ServerID != "s1" || result.Secret != "" {
		t.Fatalf("the secret must never be returned: %+v", result)
	}
	info, err := os.Stat(o.SecretFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the secret file: %v %v", info, err)
	}
	if data, _ := os.ReadFile(o.SecretFile); strings.TrimSpace(string(data)) != secret {
		t.Fatalf("it holds %q", data)
	}
}

func TestARetryProvesItselfWithTheSecretItHas(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		reply := map[string]any{"server_id": "s1", "hostname": "mail.example.com", "secret": secret}
		if calls > 1 {
			if r.Header.Get("X-Dym-Service-Secret") != secret {
				t.Error("the retry lost its credential")
			}
			reply["secret"] = nil
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	o := options(server.URL, dir)

	for range 2 {
		if _, err := Register(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	if data, _ := os.ReadFile(o.SecretFile); strings.TrimSpace(string(data)) != secret {
		t.Fatal("a retry must not touch the secret")
	}
}

func TestAServerThatAnswersWithNoSecretAndThereIsNoneIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"server_id": "s1", "secret": nil})
	}))
	defer server.Close()

	if _, err := Register(context.Background(), options(server.URL, t.TempDir())); err == nil {
		t.Fatal("a registration that gives no credential and has none cannot be taken as done")
	}
}

func TestRefusalsChangeNothingAndSayWhatToCheck(t *testing.T) {
	for status, want := range map[int]string{403: "scope mail_server:register", 409: "revoke it in Dymmer", 422: "fully qualified"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		o := options(server.URL, t.TempDir())

		_, err := Register(context.Background(), o)
		server.Close()

		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "nothing changed") {
			t.Errorf("%d: %v", status, err)
		}
		if _, statErr := os.Stat(o.SecretFile); statErr == nil {
			t.Errorf("%d: a secret file was written", status)
		}
	}
}

func TestItDoesNotAskDymmerWhenTheSecretCannotBeKept(t *testing.T) {
	asked := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer server.Close()
	dir := t.TempDir()
	o := options(server.URL, dir)
	if err := os.MkdirAll(filepath.Dir(o.SecretFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(o.SecretFile), 0o555); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}

	if _, err := Register(context.Background(), o); err == nil || asked {
		t.Fatalf("a credential must not be issued when it cannot be saved: %v, asked %v", err, asked)
	}
}

func TestAnExistingSecretThatIsNotSafeStopsEverything(t *testing.T) {
	asked := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer server.Close()

	for name, setup := range map[string]func(o Options){
		"open mode": func(o Options) {
			_ = os.WriteFile(o.SecretFile, []byte(secret), 0o644)
			_ = os.Chmod(o.SecretFile, 0o644)
		},
		"wrong size": func(o Options) { _ = os.WriteFile(o.SecretFile, []byte("short"), 0o600) },
		"a link": func(o Options) {
			_ = os.WriteFile(o.SecretFile+".real", []byte(secret), 0o600)
			_ = os.Symlink(o.SecretFile+".real", o.SecretFile)
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := options(server.URL, t.TempDir())
			_ = os.MkdirAll(filepath.Dir(o.SecretFile), 0o755)
			setup(o)

			if _, err := Register(context.Background(), o); err == nil || asked {
				t.Fatalf("got %v, asked %v", err, asked)
			}
		})
	}
}

func TestOnlyHTTPSOrLoopbackAndNeverCredentialsInTheAddress(t *testing.T) {
	for _, server := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com?token=x", "ftp://example.com"} {
		if _, err := Register(context.Background(), options(server, t.TempDir())); err == nil {
			t.Errorf("%s must be refused", server)
		}
	}
	o := options("https://example.com", t.TempDir())
	o.Kind = "builder"
	if _, err := Register(context.Background(), o); err == nil {
		t.Error("only mail and web")
	}
	o = options("https://example.com", t.TempDir())
	o.Hostname = " "
	if _, err := Register(context.Background(), o); err == nil {
		t.Error("a hostname is required")
	}
}
