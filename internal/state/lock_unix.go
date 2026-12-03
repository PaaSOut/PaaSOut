//go:build unix

package state

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// lockFile takes an exclusive lock on path (created if needed), waiting for other processes
// that hold it. The lock goes away with the process, so a crash never leaves it stuck.
func lockFile(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// tryLockFile is lockFile without the wait: when another open file (another process, or this
// one) holds path's lock it returns held and the note its holder wrote. Otherwise it takes the
// lock and writes note in the file.
func tryLockFile(path, note string) (unlock func(), held string, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EINTR {
			break
		}
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		data, _ := io.ReadAll(io.LimitReader(f, 512))
		f.Close()
		if len(data) == 0 {
			data = []byte("run")
		}
		return nil, string(data), nil
	}
	if err != nil {
		f.Close()
		return nil, "", err
	}
	if f.Truncate(0) == nil {
		_, _ = f.WriteAt([]byte(note), 0)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, "", nil
}

// crashLeavesLock: a run that crashed leaves its lock file behind (never here: the lock goes
// with the process).
const crashLeavesLock = false
