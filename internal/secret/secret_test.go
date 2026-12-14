package secret

import (
	"errors"
	"runtime"
	"testing"
)

func TestLockedMacKeychainIsExplained(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS's security(1)")
	}
	if err := explain(errors.New("exit status 36")); err != errLocked {
		t.Errorf("got %v", err)
	}
}
