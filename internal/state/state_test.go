package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Concurrent runs (two agents, or a person and an agent) each load, change and save the
// inventory: with no lock, one run's save dropped the other's server, and a shared temp file
// could be renamed away under another writer.
func TestConcurrentSavesKeepEveryServer(t *testing.T) {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	const n = 40
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("apps-%02d", i)
			if err := SaveServer(Server{Name: name, Host: "root@192.0.2.1", Provider: "ssh"}); err != nil {
				errs <- err
				return
			}
			if err := AddApp(name, "shop"); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	servers, err := Servers()
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != n {
		t.Fatalf("lost servers: %d of %d saved", len(servers), n)
	}
	for _, s := range servers {
		if len(s.Apps) != 1 {
			t.Errorf("%s lost its app: %+v", s.Name, s)
		}
	}
	entries, _ := os.ReadDir(Home())
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

func TestApprovalAndMarkWritesAreAtomic(t *testing.T) {
	t.Setenv("PAASOUT_HOME", t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = Approve("plan_x", "a") }()
		go func() { defer wg.Done(); _ = Mark("cutover:apps-1:shop") }()
	}
	wg.Wait()
	if !Approved("plan_x") || !Marked("cutover:apps-1:shop") {
		t.Error("approval or mark missing")
	}
	for _, dir := range []string{"approvals", "marks"} {
		entries, _ := os.ReadDir(filepath.Join(Home(), dir))
		if len(entries) != 1 {
			t.Errorf("%s: want one file, got %d", dir, len(entries))
		}
	}
}
