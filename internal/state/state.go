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
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return err
	}
	tmp := inventoryPath() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, inventoryPath())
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
	inv, err := load()
	if err != nil {
		return err
	}
	if s.AddedAt.IsZero() {
		s.AddedAt = time.Now().UTC()
	}
	for i := range inv.Servers {
		if inv.Servers[i].Name == s.Name {
			if s.Apps == nil {
				s.Apps = inv.Servers[i].Apps
			}
			inv.Servers[i] = s
			return save(inv)
		}
	}
	inv.Servers = append(inv.Servers, s)
	return save(inv)
}

// AddApp records that an app was deployed to a server.
func AddApp(server, app string) error {
	inv, err := load()
	if err != nil {
		return err
	}
	for i := range inv.Servers {
		if inv.Servers[i].Name != server {
			continue
		}
		for _, a := range inv.Servers[i].Apps {
			if a == app {
				return nil
			}
		}
		inv.Servers[i].Apps = append(inv.Servers[i].Apps, app)
		sort.Strings(inv.Servers[i].Apps)
		return save(inv)
	}
	return fmt.Errorf("no server named %q", server)
}

// RemoveServer forgets a server (it does nothing to the machine).
func RemoveServer(name string) (bool, error) {
	inv, err := load()
	if err != nil {
		return false, err
	}
	for i := range inv.Servers {
		if inv.Servers[i].Name == name {
			inv.Servers = append(inv.Servers[:i], inv.Servers[i+1:]...)
			return true, save(inv)
		}
	}
	return false, nil
}

// Approve records a person's approval of a plan id.
func Approve(planID, by string) error {
	dir := filepath.Join(Home(), "approvals")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rec, _ := json.Marshal(map[string]any{"plan_id": planID, "approved_by": by, "at": time.Now().UTC()})
	return os.WriteFile(filepath.Join(dir, safe(planID)+".json"), rec, 0o600)
}

// Approved reports whether a plan id was approved.
func Approved(planID string) bool {
	_, err := os.Stat(filepath.Join(Home(), "approvals", safe(planID)+".json"))
	return err == nil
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
	return os.WriteFile(filepath.Join(dir, safe(key)+".json"), rec, 0o600)
}

// Marked reports whether Mark was called for key.
func Marked(key string) bool {
	_, err := os.Stat(filepath.Join(Home(), "marks", safe(key)+".json"))
	return err == nil
}
