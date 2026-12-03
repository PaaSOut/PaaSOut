// Package state is PaaSOut's local state in $PAASOUT_HOME (default ~/.paasout): the inventory
// of servers, plan approvals and run logs. It holds no secrets.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Home is the state directory.
func Home() string {
	if h := os.Getenv("PAASOUT_HOME"); h != "" {
		return h
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return ".paasout"
	}
	return filepath.Join(dir, ".paasout")
}

// Server is one machine in the inventory.
type Server struct {
	Name      string    `json:"name"`
	Host      string    `json:"host"`              // user@address, as ssh takes it
	Address   string    `json:"address,omitempty"` // public IP
	Provider  string    `json:"provider"`          // ssh, digitalocean, ...
	ID        string    `json:"id,omitempty"`      // the provider's id
	Region    string    `json:"region,omitempty"`
	Size      string    `json:"size,omitempty"`
	MemoryMB  int       `json:"memory_mb,omitempty"`
	CreatedBy string    `json:"created_by,omitempty"` // "paasout" when PaaSOut created it
	PlanID    string    `json:"plan_id,omitempty"`    // the plan whose apply created it
	Apps      []string  `json:"apps,omitempty"`
	AddedAt   time.Time `json:"added_at"`
}

type inventory struct {
	Servers []Server `json:"servers"`
}

func inventoryPath() string { return filepath.Join(Home(), "servers.json") }

func load() (inventory, error) {
	var inv inventory
	data, err := os.ReadFile(inventoryPath())
	if errors.Is(err, os.ErrNotExist) {
		return inv, nil
	}
	if err != nil {
		return inv, err
	}
	if err := json.Unmarshal(data, &inv); err != nil {
		return inv, fmt.Errorf("%s is not valid JSON: %w", inventoryPath(), err)
	}
	return inv, nil
}

func save(inv inventory) error {
	sort.Slice(inv.Servers, func(i, j int) bool { return inv.Servers[i].Name < inv.Servers[j].Name })
	data, _ := json.MarshalIndent(inv, "", "  ")
	return writeAtomic(inventoryPath(), append(data, '\n'))
}

// writeAtomic writes data to path through a temp file of its own in the same directory, so a
// reader never sees a half-written file and concurrent writers never share a temp file.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// inventoryMu serialises updates within this process; the file lock serialises them across
// processes (two agents, or a person and an agent, running at once).
var inventoryMu sync.Mutex

// update runs a load-modify-save of the inventory under an exclusive lock. fn returns whether
// to save.
func update(fn func(inv *inventory) (bool, error)) error {
	inventoryMu.Lock()
	defer inventoryMu.Unlock()
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(inventoryPath() + ".lock")
	if err != nil {
		return fmt.Errorf("locking the inventory: %w", err)
	}
	defer unlock()
	inv, err := load()
	if err != nil {
		return err
	}
	changed, err := fn(&inv)
	if err != nil || !changed {
		return err
	}
	return save(inv)
}

// Servers lists the inventory.
func Servers() ([]Server, error) {
	inv, err := load()
	return inv.Servers, err
}

// FindServer returns a server by name.
func FindServer(name string) (*Server, error) {
	inv, err := load()
	if err != nil {
		return nil, err
	}
	for i := range inv.Servers {
		if inv.Servers[i].Name == name {
			return &inv.Servers[i], nil
		}
	}
	return nil, nil
}

// FindServerByHost returns a server by its ssh host, if registered.
func FindServerByHost(host string) (*Server, error) {
	inv, err := load()
	if err != nil {
		return nil, err
	}
	for i := range inv.Servers {
		if inv.Servers[i].Host == host {
			return &inv.Servers[i], nil
		}
	}
	return nil, nil
}

// SaveServer adds or replaces a server (by name).
func SaveServer(s Server) error {
	if s.AddedAt.IsZero() {
		s.AddedAt = time.Now().UTC()
	}
	return update(func(inv *inventory) (bool, error) {
		for i := range inv.Servers {
			if inv.Servers[i].Name == s.Name {
				if s.Apps == nil {
					s.Apps = inv.Servers[i].Apps
				}
				inv.Servers[i] = s
				return true, nil
			}
		}
		inv.Servers = append(inv.Servers, s)
		return true, nil
	})
}

// AddApp records that an app was deployed to a server.
func AddApp(server, app string) error {
	return update(func(inv *inventory) (bool, error) {
		for i := range inv.Servers {
			if inv.Servers[i].Name != server {
				continue
			}
			for _, a := range inv.Servers[i].Apps {
				if a == app {
					return false, nil
				}
			}
			inv.Servers[i].Apps = append(inv.Servers[i].Apps, app)
			sort.Strings(inv.Servers[i].Apps)
			return true, nil
		}
		return false, fmt.Errorf("no server named %q", server)
	})
}

// RemoveServer forgets a server (it does nothing to the machine).
func RemoveServer(name string) (bool, error) {
	found := false
	err := update(func(inv *inventory) (bool, error) {
		for i := range inv.Servers {
			if inv.Servers[i].Name == name {
				inv.Servers = append(inv.Servers[:i], inv.Servers[i+1:]...)
				found = true
				return true, nil
			}
		}
		return false, nil
	})
	return found, err
}

// Approve records a person's approval of a plan id.
func Approve(planID, by string) error {
	dir := filepath.Join(Home(), "approvals")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rec, _ := json.Marshal(map[string]any{"plan_id": planID, "approved_by": by, "at": time.Now().UTC()})
	return writeAtomic(filepath.Join(dir, safe(planID)+".json"), rec)
}

// Approved reports whether a plan id was approved. Only an approval record counts, not any
// file at its path (an agent's tools can write files, e.g. a plan file through plan's --out).
func Approved(planID string) bool {
	data, err := os.ReadFile(filepath.Join(Home(), "approvals", safe(planID)+".json"))
	if err != nil {
		return false
	}
	var rec map[string]json.RawMessage
	if json.Unmarshal(data, &rec) != nil {
		return false
	}
	var id string
	_, by := rec["approved_by"]
	return by && json.Unmarshal(rec["plan_id"], &id) == nil && id == planID
}

// ApproveBound records a person's approval of id for exactly what digest describes (e.g. a
// cutover's target server and data sources): ApprovedFor checks the digest still matches.
func ApproveBound(id, by, digest string) error {
	dir := filepath.Join(Home(), "approvals")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rec, _ := json.Marshal(map[string]any{"plan_id": id, "approved_by": by, "at": time.Now().UTC(), "digest": digest})
	return writeAtomic(filepath.Join(dir, safe(id)+".json"), rec)
}

// ApprovedFor reports whether id was approved (exists) and whether that approval was for digest
// (matches). An approval recorded without a digest matches nothing.
func ApprovedFor(id, digest string) (exists, matches bool) {
	data, err := os.ReadFile(filepath.Join(Home(), "approvals", safe(id)+".json"))
	if err != nil {
		return false, false
	}
	var rec struct {
		Digest string `json:"digest"`
	}
	_ = json.Unmarshal(data, &rec)
	return true, rec.Digest != "" && rec.Digest == digest
}

func safe(id string) string {
	out := []rune{}
	for _, r := range id {
		if r == ':' || r == '/' {
			r = '_'
		}
		out = append(out, r)
	}
	return string(out)
}

// Unapprove removes an approval (an approval for a one-off step is used up once it's done).
func Unapprove(planID string) error {
	err := os.Remove(filepath.Join(Home(), "approvals", safe(planID)+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Mark records that something happened (e.g. "cutover:<server>:<app>").
func Mark(key string) error {
	dir := filepath.Join(Home(), "marks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rec, _ := json.Marshal(map[string]any{"key": key, "at": time.Now().UTC()})
	return writeAtomic(filepath.Join(dir, safe(key)+".json"), rec)
}

// Marked reports whether Mark was called for key.
func Marked(key string) bool {
	_, err := os.Stat(filepath.Join(Home(), "marks", safe(key)+".json"))
	return err == nil
}

// HeldError is Hold finding a lock another run holds.
type HeldError struct {
	Key string // the lock's key, e.g. "plan-<id>"
	By  string // what holds it, as its holder wrote it: "apply", "cutover", "remove"
	// Path is the lock file, when a crashed run can leave it behind (deleting it frees the lock).
	Path string
}

func (e *HeldError) Error() string { return fmt.Sprintf("another %s holds %s", e.By, e.Key) }

// Hold takes the exclusive locks named by keys in Home()/locks, in order, without waiting:
// one run at a time per plan or per server, across processes and within one (two UI tabs).
// what says what holds them ("apply"), for the run that finds them held. When one is held it
// releases the others and returns a *HeldError. The locks go when release is called or the
// process ends.
func Hold(what string, keys ...string) (release func(), err error) {
	dir := filepath.Join(Home(), "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var unlocks []func()
	release = func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
	for _, k := range keys {
		path := filepath.Join(dir, safe(k)+".lock")
		unlock, held, err := tryLockFile(path, what)
		if err != nil || held != "" {
			release()
			if err != nil {
				return nil, fmt.Errorf("locking %s: %w", k, err)
			}
			he := &HeldError{Key: k, By: held}
			if crashLeavesLock {
				he.Path = path
			}
			return nil, he
		}
		unlocks = append(unlocks, unlock)
	}
	return release, nil
}
