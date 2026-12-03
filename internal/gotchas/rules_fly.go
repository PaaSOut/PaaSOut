package gotchas

import (
	"regexp"
	"strings"
)

const flyKind = "fly-io"

func init() {
	register(Rule{ID: "fly-volumes", Title: "Fly volumes hold data that must be moved", Sources: []string{flyKind}, Check: checkFlyVolumes})
	register(Rule{ID: "fly-auto-stop", Title: "Machines stopped when idle (scale to zero)", Sources: []string{flyKind}, Check: checkFlyAutoStop})
	register(Rule{ID: "fly-multi-region", Title: "Machines in several regions", Sources: []string{flyKind}, Check: checkFlyRegions})
	register(Rule{ID: "fly-private-network", Title: "Fly private networking (.internal, .flycast)", Sources: []string{flyKind}, Check: checkFlyPrivate})
	register(Rule{ID: "fly-platform-env", Title: "FLY_* variables Fly sets on every Machine", Sources: []string{flyKind}, Check: checkFlyEnv})
	register(Rule{ID: "fly-registry", Title: "Image in Fly's private registry", Sources: []string{flyKind}, Check: checkFlyRegistry})
	register(Rule{ID: "fly-certificates", Title: "Custom domains are Fly certificates", Sources: []string{flyKind}, Check: checkFlyCerts})
	register(Rule{ID: "fly-tcp-services", Title: "Raw TCP services", Sources: []string{flyKind}, Check: checkFlyTCP})
}

func checkFlyVolumes(in Input) []Finding {
	vols := extraList(in.App, "volumes")
	if len(vols) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app mounts Fly volumes (" + strings.Join(vols, ", ") + "). Their data stays on Fly, and PaaSOut doesn't mount a volume for the app, so anything written there (SQLite files, uploads) is lost on redeploy.",
		Fix:    "Copy the data out before cutover (`fly ssh sftp get`, or `fly ssh console -C 'tar c /data'`), add a volume for that path to the generated compose.yml, and restore it there. Stop writes on Fly while you copy.",
	}}
}

func checkFlyAutoStop(in Input) []Finding {
	mode := in.App.Extra["auto_stop"]
	if mode == "" {
		return nil
	}
	did := "stopped"
	if mode == "suspend" {
		did = "suspended"
	}
	return []Finding{{Severity: Warning,
		Detail: "Fly " + did + " idle Machines and started them again on the next request (auto_stop_machines). On the server every container runs all the time, so the memory and CPU are always in use, and the server must be sized for all of them.",
		Fix:    "Nothing to do for most apps: no cold starts any more. Check the suggested server size covers every component running at once.",
	}}
}

func checkFlyRegions(in Input) []Finding {
	regions := extraList(in.App, "regions")
	if len(regions) < 2 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Machines ran in " + strings.Join(regions, ", ") + ", and Fly routed each visitor to the nearest one. One server is in one region: visitors far from it get more latency, and any per-region setup (read replicas, PRIMARY_REGION checks) collapses to one.",
		Fix:    "Pick the server region nearest most users (PaaSOut suggests " + in.App.Region + "), and put a CDN such as Cloudflare in front for static assets.",
	}}
}

func checkFlyPrivate(in Input) []Finding {
	keys := extraList(in.App, "fly_private_hosts")
	where := ""
	if len(keys) > 0 {
		where = "variables " + strings.Join(keys, ", ")
	} else if in.RepoDir != "" {
		if f := grepRepo(in.RepoDir, flyPrivateRe); f != "" {
			where = "the code (" + f + ")"
		}
	}
	if where == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app reaches other Fly apps over Fly's private network (6PN) by .internal or .flycast hostnames, in " + where + ". Those names only resolve inside Fly.",
		Fix:    "Migrate those apps too, or expose them publicly (with auth) and point the variables at their public hostnames. Within this app, components reach each other as <app>-<component> on the server.",
	}}
}

var flyPrivateRe = regexp.MustCompile(`[a-z0-9-]+\.(internal|flycast)\b|fly-local-6pn`)
var flyEnvRe = regexp.MustCompile(`FLY_(APP_NAME|MACHINE_ID|ALLOC_ID|REGION|PUBLIC_IP|PRIVATE_IP|PROCESS_GROUP|IMAGE_REF|MACHINE_VERSION|VM_MEMORY_MB)|PRIMARY_REGION`)

func checkFlyEnv(in Input) []Finding {
	f := Finding{Severity: Info,
		Detail: "Fly sets FLY_APP_NAME, FLY_REGION, FLY_MACHINE_ID, FLY_PROCESS_GROUP, FLY_PRIVATE_IP, PRIMARY_REGION and others on every Machine. They aren't set on the server.",
		Fix:    "Code that checks them (e.g. `if ENV[\"FLY_APP_NAME\"]` to turn on Fly-only behaviour) takes the non-Fly path, which is usually what you want."}
	if in.RepoDir != "" {
		if file := grepRepo(in.RepoDir, flyEnvRe); file != "" {
			f.Severity = Warning
			f.Detail += " The code reads them (" + file + ")."
			f.Fix = "Check what that code does without them; set any it needs (e.g. PRIMARY_REGION) in --env-file."
		}
	}
	return []Finding{f}
}

func checkFlyRegistry(in Input) []Finding {
	img := in.App.Extra["fly_registry"]
	if img == "" {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The deployed image " + img + " lives in Fly's private registry (registry.fly.io), which the server can't pull from without a Fly token.",
		Fix:    "Prefer analyzing the repo's fly.toml so the server builds from source. Or put PAASOUT_REGISTRY_USER=x and PAASOUT_REGISTRY_PASSWORD=<a Fly deploy token> in --env-file, and remember the image stops updating once you leave Fly.",
	}}
}

func checkFlyCerts(in Input) []Finding {
	if len(in.App.Domains) > 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "Custom domains on Fly are certificates (`fly certs list`), which neither fly.toml nor the Machines API include, so PaaSOut doesn't know them.",
		Fix:    "List them with `fly certs list -a " + in.App.Name + "` and add each hostname to the site line of the app's Caddyfile.tmpl (/opt/paasout/apps/<app>/) before switching DNS.",
	}}
}

func checkFlyTCP(in Input) []Finding {
	ports := extraList(in.App, "tcp_services")
	if len(ports) == 0 {
		return nil
	}
	return []Finding{{Severity: Warning,
		Detail: "The app exposes raw TCP (or UDP) services on internal ports " + strings.Join(ports, ", ") + ". PaaSOut's edge only routes HTTP(S).",
		Fix:    "Publish those ports in the generated compose.yml and open them in the server's firewall, if they must stay public.",
	}}
}
