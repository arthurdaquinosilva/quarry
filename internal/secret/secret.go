// Package secret keeps passwords in the system keychain: the macOS
// Keychain, the Secret Service (GNOME Keyring, KWallet) on Linux, the
// Credential Manager on Windows. Each password is stored under the
// service "quarry" and the connection's name.
//
// When there is no keychain (a headless Linux box without a Secret
// Service), every call fails with an error that says so and what to use
// instead, never silently.
package secret

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

// Service is the keychain service quarry's passwords are filed under.
const Service = "quarry"

// ErrNotFound means the keychain holds no password for the connection.
var ErrNotFound = errors.New("no password in the keychain")

// Store gets and keeps passwords by connection name.
type Store interface {
	Get(name string) (string, error)
	Set(name, password string) error
	Delete(name string) error
}

// System is the system keychain.
var System Store = system{}

type system struct{}

func (system) Get(name string) (string, error) {
	pw, err := keyring.Get(Service, name)
	return pw, explain(err)
}

func (system) Set(name, password string) error { return explain(keyring.Set(Service, name, password)) }

func (system) Delete(name string) error { return explain(keyring.Delete(Service, name)) }

// errLocked is macOS's keychain locked where it cannot ask to be
// unlocked: security(1) exits 36, "User interaction is not allowed".
var errLocked = errors.New("the macOS keychain is locked, and cannot ask to be unlocked from this terminal " +
	"(tmux and ssh sessions run outside the desktop): run security unlock-keychain here, " +
	"then connect again; until then quarry asks for the password each time")

// Writable says why passwords cannot be saved, if they cannot: on macOS,
// a locked keychain reads (missing passwords) but refuses to save. It
// asks the keychain without changing it.
func (system) Writable() error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	err := exec.Command("/usr/bin/security", "show-keychain-info").Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 36 {
		return errLocked
	}
	return nil
}

// explain turns a keyring error into one that says what to do. It never
// includes the password: go-keyring's errors do not carry it.
func explain(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, keyring.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, keyring.ErrUnsupportedPlatform):
		return fmt.Errorf("no keychain on %s: use password = \"env\" or \"prompt\"", runtime.GOOS)
	}
	msg := err.Error()
	if runtime.GOOS == "darwin" && strings.Contains(msg, "exit status 36") {
		return errLocked
	}
	if runtime.GOOS == "linux" && (strings.Contains(msg, "org.freedesktop.secrets") || strings.Contains(msg, "dbus") || strings.Contains(msg, "DBus")) {
		return fmt.Errorf("no Secret Service to keep passwords in (install and unlock gnome-keyring or KWallet, or use password = \"env\" or \"prompt\"): %v", err)
	}
	return fmt.Errorf("keychain: %v", err)
}

// Memory is a keychain in memory, for tests.
type Memory struct {
	mu sync.Mutex
	m  map[string]string
	// Err, when set, is what every call fails with: a missing keychain.
	Err error
}

func (k *Memory) Get(name string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Err != nil {
		return "", k.Err
	}
	pw, ok := k.m[name]
	if !ok {
		return "", ErrNotFound
	}
	return pw, nil
}

func (k *Memory) Set(name, password string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Err != nil {
		return k.Err
	}
	if k.m == nil {
		k.m = map[string]string{}
	}
	k.m[name] = password
	return nil
}

func (k *Memory) Delete(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Err != nil {
		return k.Err
	}
	if _, ok := k.m[name]; !ok {
		return ErrNotFound
	}
	delete(k.m, name)
	return nil
}
