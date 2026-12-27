package filelock

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const helperEnv = "FILELOCK_TEST_HOLD"

// TestMain doubles as the "other process": with helperEnv set the test binary
// takes the lock, reports it on stdout, and holds it until it is killed.
func TestMain(m *testing.M) {
	if path := os.Getenv(helperEnv); path != "" {
		if _, err := Lock(context.Background(), path); err != nil {
			os.Exit(3)
		}
		_, _ = os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		os.Exit(4)
	}
	os.Exit(m.Run())
}

func TestLockExcludesAnotherProcessAndIsReleasedWhenItDies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	holder := exec.Command(exe)
	holder.Env = append(os.Environ(), helperEnv+"="+path)
	stdout, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Process.Kill(); _ = holder.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("holder did not take the lock: %q, %v", line, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock held by another process must not be granted, got %v", err)
	}

	// A crashed holder must not leave the lock behind.
	_ = holder.Process.Kill()
	_ = holder.Wait()
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	unlock, err := Lock(ctx, path)
	if err != nil {
		t.Fatalf("lock must be free once its holder died: %v", err)
	}
	unlock()
}

func TestLockExcludesWithinOneProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	unlock, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Lock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second lock must wait, got %v", err)
	}
	unlock()

	unlock, err = Lock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	unlock()

	// The guarded file itself is never created or touched by locking.
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("locking must not create the guarded file, got %v", err)
	}
}
