//go:build !unix

package state

import (
	"errors"
	"os"
	"time"
)

// staleLock is how old a lock file may get before it's taken to be left by a crashed run:
// every locked section is a quick load-modify-save.
const staleLock = 30 * time.Second

// lockFile takes an exclusive lock on path by creating it exclusively, waiting while another
// run holds it.
func lockFile(path string) (unlock func(), err error) {
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if st, serr := os.Stat(path); serr == nil && time.Since(st.ModTime()) > staleLock {
			_ = os.Remove(path)
			continue
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tryLockFile is lockFile without the wait: when the file exists another run holds it, and
// held is the note it wrote. A run lock is held for minutes, so its age says nothing: a crashed
// run leaves the file behind, and HeldError names it.
func tryLockFile(path, note string) (unlock func(), held string, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		data, _ := os.ReadFile(path)
		if len(data) == 0 {
			data = []byte("run")
		}
		return nil, string(data), nil
	}
	if err != nil {
		return nil, "", err
	}
	_, _ = f.WriteString(note)
	f.Close()
	return func() { _ = os.Remove(path) }, "", nil
}

// crashLeavesLock: a run that crashed leaves its lock file behind.
const crashLeavesLock = true
