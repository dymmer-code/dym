// Package serviceregistration registers this paired host with Dymmer as a mail server or a web server, and keeps the
// secret that Dymmer gives for it. It is the same as registering a builder: the owner of the host does it from the host,
// with a token that has the scope for it, and the secret is written where the plugin of that server will read it.
package serviceregistration

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dymmer-code/dym/internal/version"
)

// Kinds that can be registered: the path they use in the API of Dymmer.
const (
	Mail = "mail"
	Web  = "web"
)

// Options says what to register and with what. SecretFile is where the secret of the profile is written, and also where
// the one that was given before is read to prove a retry.
type Options struct {
	Kind, Server, HostID, HostSecret, Token, Hostname, Name, SecretFile, CAFile string
}

// Result is the server that Dymmer registered. The secret is never in it: it is already in the file.
type Result struct {
	ServerID string `json:"server_id"`
	Hostname string `json:"hostname"`
	Secret   string `json:"secret,omitempty"`
	// Enabled is false when the user has no right for this server yet: it is registered and has its secret, but it
	// cannot sync with Dymmer until the user has one. An answer that says nothing is taken as enabled.
	Enabled *bool `json:"enabled,omitempty"`
}

// Working says whether Dymmer lets the server sync.
func (r Result) Working() bool { return r.Enabled == nil || *r.Enabled }

// Register asks Dymmer to register the host and writes the secret that it gives. Nothing is changed in the host unless
// Dymmer accepts, and the file is checked to be writable before asking, so a secret is never issued that cannot be kept.
func Register(ctx context.Context, o Options) (Result, error) {
	if o.Kind != Mail && o.Kind != Web {
		return Result{}, fmt.Errorf("%q is not a kind of server", o.Kind)
	}
	base, err := url.Parse(o.Server)
	if err != nil || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname()))) {
		return Result{}, errors.New("Dymmer requires HTTPS (HTTP is allowed only on loopback)")
	}
	if strings.TrimSpace(o.Hostname) == "" {
		return Result{}, errors.New("a hostname is required")
	}

	existing, err := readSecret(o.SecretFile)
	if err != nil {
		return Result{}, err
	}
	if err := writable(o.SecretFile); err != nil {
		return Result{}, err
	}

	endpoint := *base
	endpoint.Path = strings.TrimRight(base.Path, "/") + "/api/v1/hosts/" + o.Kind
	payload, _ := json.Marshal(map[string]string{"hostname": o.Hostname, "name": o.Name})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Authorization", "Bearer "+o.Token)
	req.Header.Set("User-Agent", version.UserAgent())
	req.Header.Set("X-Dym-Host", o.HostID)
	req.Header.Set("X-Dym-Secret", o.HostSecret)
	req.Header.Set("Content-Type", "application/json")
	if existing != "" {
		req.Header.Set("X-Dym-Service-Secret", existing)
	}

	client, err := httpClient(o.CAFile)
	if err != nil {
		return Result{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("registration connection failed; nothing changed in this host: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{}, refused(resp.StatusCode, o.Kind)
	}

	var result Result
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&result); err != nil || result.ServerID == "" {
		return Result{}, errors.New("invalid registration response")
	}
	switch {
	case result.Secret != "":
		if len(result.Secret) != 43 {
			return Result{}, errors.New("invalid credential response")
		}
		if existing != "" {
			return Result{}, errors.New("unexpected credential rotation")
		}
		if err := atomicWrite(o.SecretFile, []byte(result.Secret+"\n")); err != nil {
			return Result{}, errors.New("the server was registered but its credential could not be saved; revoke it in Dymmer and register again")
		}
	case existing == "":
		return Result{}, errors.New("missing profile credential")
	}
	result.Secret = ""
	return result, nil
}

// refused explains a refusal without repeating what the server said: it says what to check.
func refused(status int, kind string) error {
	switch status {
	case http.StatusForbidden:
		return fmt.Errorf("registration refused (HTTP 403); nothing changed in this host. Check that the token has the scope %s_server:register and no restrictions, that this host is yours, and that its daemon is paired", kind)
	case http.StatusConflict:
		return fmt.Errorf("registration refused (HTTP 409); nothing changed in this host. Either this host already has a %s server (and the secret file is missing: revoke it in Dymmer first), or that hostname belongs to another server", kind)
	case http.StatusUnprocessableEntity, http.StatusBadRequest:
		return fmt.Errorf("registration refused (HTTP %d); nothing changed in this host. The hostname has to be a fully qualified name", status)
	}
	return fmt.Errorf("registration refused (HTTP %d); nothing changed in this host", status)
}

func httpClient(caFile string) (*http.Client, error) {
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if caFile == "" {
		return client, nil
	}
	cert, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, err
	}
	if !roots.AppendCertsFromPEM(cert) {
		return nil, errors.New("invalid CA certificate")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	client.Transport = transport
	return client, nil
}

// readSecret reads the secret that is already in the file, if any: it has to be exactly what Dymmer gives (43 characters,
// 0600, a regular file), or nothing is done.
func readSecret(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("the secret file is not a regular file; no changes made")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("the existing secret file must have mode 0600; no changes made")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if len(secret) != 43 {
		return "", errors.New("invalid existing profile secret; no changes made")
	}
	return secret, nil
}

// writable checks that the secret can be written, making the directory (only the owner can enter it) when it is not
// there, before Dymmer is asked to issue anything.
func writable(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".dym-register-check-*")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dym-register-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func loopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
