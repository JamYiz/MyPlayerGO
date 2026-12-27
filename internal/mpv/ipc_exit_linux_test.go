package mpv

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// An mpv that ends at the start is noticed at once, and can still be waited
// for.
func TestExitCode(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 0.3; exit 127")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if code, ended := exitCode(cmd.Process); ended {
		t.Fatalf("still running, but ended with %d", code)
	}
	t0 := time.Now()
	_, err := dialStarted(filepath.Join(t.TempDir(), "none.sock"), 6*time.Second, cmd)
	var se startError
	if !errors.As(err, &se) || se.code != 127 || time.Since(t0) > 3*time.Second {
		t.Fatalf("%v after %v", err, time.Since(t0))
	}
	var ee *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &ee) || ee.ExitCode() != 127 {
		t.Fatalf("Wait: %v", err)
	}
}
