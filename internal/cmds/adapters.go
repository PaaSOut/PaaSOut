package cmds

// Every adapter registers itself in init(); importing it here is all it takes to appear in the
// CLI, the MCP tools, `paasout sources` and `paasout targets`. One line per adapter.
import (
	_ "github.com/paasout/paasout/internal/providers/digitalocean"
	_ "github.com/paasout/paasout/internal/providers/hetzner"
	_ "github.com/paasout/paasout/internal/providers/lightsail"
	_ "github.com/paasout/paasout/internal/providers/linode"
	_ "github.com/paasout/paasout/internal/providers/scaleway"
	_ "github.com/paasout/paasout/internal/providers/vultr"
	_ "github.com/paasout/paasout/internal/runtimes/compose"
	_ "github.com/paasout/paasout/internal/runtimes/coolify"
	_ "github.com/paasout/paasout/internal/runtimes/dokku"
	_ "github.com/paasout/paasout/internal/runtimes/dokploy"
	_ "github.com/paasout/paasout/internal/runtimes/kamal"
	_ "github.com/paasout/paasout/internal/sources/compose"
	_ "github.com/paasout/paasout/internal/sources/digitalocean"
	_ "github.com/paasout/paasout/internal/sources/fly"
	_ "github.com/paasout/paasout/internal/sources/heroku"
	_ "github.com/paasout/paasout/internal/sources/netlify"
	_ "github.com/paasout/paasout/internal/sources/railway"
	_ "github.com/paasout/paasout/internal/sources/render"
	_ "github.com/paasout/paasout/internal/sources/vercel"
)
