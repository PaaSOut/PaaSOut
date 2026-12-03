package cmds

// Every adapter registers itself in init(); importing it here is all it takes to appear in the
// CLI, the MCP tools, `paasout sources` and `paasout targets`. One line per adapter.
import (
	_ "github.com/hillelcoren/paasout/internal/providers/digitalocean"
	_ "github.com/hillelcoren/paasout/internal/runtimes/compose"
	_ "github.com/hillelcoren/paasout/internal/sources/digitalocean"
)
