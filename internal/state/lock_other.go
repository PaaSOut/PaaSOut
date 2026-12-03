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
