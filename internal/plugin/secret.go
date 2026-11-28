package plugin

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// ErrNoSecret is what Secret says when the host has no secret of the profile: a plugin can still run, without it.
var ErrNoSecret = errors.New("no secret of the profile")

var secretPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// Secret reads the secret of the profile of one kind (`mail` or `web`) of this host. It is the credential of the server
// with Dymmer, so the file is only used if it is exactly what is expected: a regular file that is not reached through a link, owned by who runs dym,
// that nobody else can read, with a token of the expected form. Anything else is an error and nothing is sent.
func (l Locations) Secret(kind string) (string, error) {
	path := l.SecretFile(kind)
	file, err := openNoFollow(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoSecret
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s: it is not a regular file", path)
	}
	if err := l.checkSecretOwner(info); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s: it can be read by others (mode %o); it has to be 0600", path, info.Mode().Perm())
	}

	data, err := io.ReadAll(io.LimitReader(file, 128))
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if !secretPattern.MatchString(secret) {
		return "", fmt.Errorf("%s: it does not have the form of a secret", path)
	}
	return secret, nil
}

// Env is the environment of a plugin: the one of dym, plus the name of the plugin, the program of dym to call back, and
// the secret of the profile as DYMMER_TOKEN, which wins over any token that was already in the environment. The plugin
// never reads the secret from a file, and has nothing to store.
func Env(environ []string, name, dymPath, secret string) []string {
	env := make([]string, 0, len(environ)+3)
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if key == "DYM_PLUGIN" || key == "DYM_BIN" || (secret != "" && key == "DYMMER_TOKEN") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "DYM_PLUGIN="+name)
	if dymPath != "" {
		env = append(env, "DYM_BIN="+dymPath)
	}
	if secret != "" {
		env = append(env, "DYMMER_TOKEN="+secret)
	}
	return env
}
