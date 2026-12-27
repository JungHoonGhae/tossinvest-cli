// Package filelock serializes read-modify-write cycles on a state file across
// tossctl processes (CLI, cron, MCP server, streams).
//
// The lock lives on a sibling "<path>.lock" file rather than on the state file
// itself, because atomicfile replaces the state file on every write and a lock
// on the replaced file would protect nothing. The .lock file is never deleted:
// removing it would let two processes lock two different files of that name.
// The operating system drops the lock when its holder exits, even on a crash.
package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const retryInterval = 10 * time.Millisecond

// Lock takes the exclusive lock guarding path, waiting until it is free or ctx
// ends. It also excludes other Lock calls in the same process and is not
// reentrant. On a filesystem that cannot lock files it succeeds without
// excluding anyone, which is what tossctl did before locking existed.
func Lock(ctx context.Context, path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		locked, err := tryLock(f)
		if errors.Is(err, errors.ErrUnsupported) {
			f.Close()
			return func() {}, nil
		}
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		if locked {
			return func() {
				_ = unlockFile(f)
				f.Close()
			}, nil
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("waiting for %s held by another process: %w", f.Name(), ctx.Err())
		case <-time.After(retryInterval):
		}
	}
}
