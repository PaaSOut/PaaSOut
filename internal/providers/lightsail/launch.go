package lightsail

import (
	"fmt"
	"strconv"
	"strings"
)

// launchScript turns PaaSOut's cloud-config into a Lightsail launch script. Lightsail runs
// userData as a shell script (it wraps it with its own setup, so a #cloud-config document would
// not be read as one), as root, on first boot. Only the cloud-config subset PaaSOut uses is
// understood: package_update, packages: [...] and runcmd items of the form [sh, -c, "..."];
// anything else is an error rather than silently skipped. A non-empty authorizedKey is added to
// the ubuntu user's authorized_keys first, so keys Lightsail can't import (it takes ssh-rsa
// only) still let PaaSOut in.
func launchScript(cloudConfig, authorizedKey string) (string, error) {
	var b strings.Builder
	b.WriteString("#!/bin/bash\n# PaaSOut first-boot setup (from its cloud-config)\nexport DEBIAN_FRONTEND=noninteractive\n")
	if authorizedKey != "" {
		if strings.ContainsAny(authorizedKey, "'\n") {
			return "", fmt.Errorf("unexpected characters in the SSH public key")
		}
		fmt.Fprintf(&b, "install -d -m 700 -o ubuntu -g ubuntu /home/ubuntu/.ssh\n"+
			"grep -qxF '%[1]s' /home/ubuntu/.ssh/authorized_keys 2>/dev/null || echo '%[1]s' >> /home/ubuntu/.ssh/authorized_keys\n"+
			"chown ubuntu:ubuntu /home/ubuntu/.ssh/authorized_keys && chmod 600 /home/ubuntu/.ssh/authorized_keys\n", authorizedKey)
	}
	apt := "apt-get -o DPkg::Lock::Timeout=300"
	inRuncmd := false
	for _, line := range strings.Split(cloudConfig, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || trimmed == "#cloud-config":
		case trimmed == "package_update: true":
			inRuncmd = false
			b.WriteString(apt + " update -y\n")
		case strings.HasPrefix(trimmed, "packages:"):
			inRuncmd = false
			list := strings.TrimSpace(strings.TrimPrefix(trimmed, "packages:"))
			if !strings.HasPrefix(list, "[") || !strings.HasSuffix(list, "]") {
				return "", fmt.Errorf("launch script: unsupported packages line %q", trimmed)
			}
			var pkgs []string
			for _, p := range strings.Split(strings.Trim(list, "[]"), ",") {
				if p = strings.TrimSpace(p); p != "" {
					pkgs = append(pkgs, p)
				}
			}
			b.WriteString(apt + " install -y " + strings.Join(pkgs, " ") + "\n")
		case trimmed == "runcmd:":
			inRuncmd = true
		case inRuncmd && strings.HasPrefix(trimmed, "- [sh, -c, ") && strings.HasSuffix(trimmed, "]"):
			cmd, err := strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(trimmed, "- [sh, -c, "), "]"))
			if err != nil {
				return "", fmt.Errorf("launch script: unsupported runcmd item %q", trimmed)
			}
			b.WriteString("sh -c " + shellQuote(cmd) + "\n")
		default:
			return "", fmt.Errorf("launch script: unsupported cloud-config line %q", trimmed)
		}
	}
	return b.String(), nil
}

// shellQuote single-quotes s for sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
