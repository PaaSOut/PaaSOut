package state

import (
	"errors"
	"os"
	"path/filepath"
)

// RemoveApp forgets that an app is on a server (paasout remove took it off). It reports whether
// the inventory listed it.
func RemoveApp(server, app string) (bool, error) {
	found := false
	err := update(func(inv *inventory) (bool, error) {
		for i := range inv.Servers {
			if inv.Servers[i].Name != server {
				continue
			}
			apps := inv.Servers[i].Apps[:0:0]
			for _, a := range inv.Servers[i].Apps {
				if a == app {
					found = true
				} else {
					apps = append(apps, a)
				}
			}
			inv.Servers[i].Apps = apps
		}
		return found, nil
	})
	return found, err
}

// Unmark undoes Mark.
func Unmark(key string) error {
	err := os.Remove(filepath.Join(Home(), "marks", safe(key)+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
