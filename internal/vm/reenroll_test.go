package vm

import (
	"strings"
	"testing"
)

func TestReenrollSharesMachineLock(t *testing.T) {
	dir := t.TempDir()
	lock, err := lockMachine(dir)
	if err != nil {
		t.Fatal(err)
	}
	reenroll := func() error {
		return reenrollGuest(t.Context(), dir, "test-0", "test-0.example.ts.net", "", true)
	}
	err = reenroll()
	lock.Close()
	if err == nil || !strings.Contains(err.Error(), "acquire VM lifecycle lock") {
		t.Fatalf("re-enrollment with a held lock returned %v", err)
	}
	if err := reenroll(); err == nil || err.Error() != "QEMU is stopped" {
		t.Fatalf("re-enrollment after releasing the lock returned %v", err)
	}
}
