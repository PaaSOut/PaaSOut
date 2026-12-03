// Package compose reads a Docker Compose file in a repo (compose.yaml, docker-compose.yml):
// the "already containerised" app. Services that build become git builds of the repo's origin
// remote, image services keep their image, well-known database images become databases, the
// service publishing an HTTP port becomes the web service and the rest are workers.
//
// It follows the Compose Specification:
//   - https://docs.docker.com/reference/compose-file/ (and /services/, /build/, /deploy/,
//     /interpolation/, /extension/)
//   - https://github.com/compose-spec/compose-spec/blob/main/spec.md
package compose

import (
	"fmt"
	"strconv"
	"strings"
)

// File is the part of a compose file PaaSOut reads. Fields with several documented forms
// (short and long syntax) are kept as any and normalised by the helpers below.
type File struct {
	Name     string         `yaml:"name"`
	Services map[string]any `yaml:"-"` // decoded in order from the node, see parse
	Volumes  map[string]any `yaml:"volumes"`
	Networks map[string]any `yaml:"networks"`
	Secrets  map[string]any `yaml:"secrets"`
	Configs  map[string]any `yaml:"configs"`
}

// Service is one compose service.
type Service struct {
	Image       string         `yaml:"image"`
	Build       any            `yaml:"build"` // a context path, or {context, dockerfile, args, target}
	Command     any            `yaml:"command"`
	Entrypoint  any            `yaml:"entrypoint"`
	Environment any            `yaml:"environment"` // a map, or a list of KEY=VALUE
	EnvFile     any            `yaml:"env_file"`    // a path, a list of paths, or a list of {path, required}
	Ports       []any          `yaml:"ports"`       // "8080:80", "80", or {target, published, protocol}
	Expose      []any          `yaml:"expose"`
	Volumes     []any          `yaml:"volumes"` // "name:/path", "./dir:/path", or {type, source, target}
	Healthcheck *Healthcheck   `yaml:"healthcheck"`
	Deploy      *Deploy        `yaml:"deploy"`
	DependsOn   any            `yaml:"depends_on"` // a list, or a map name -> {condition}
	Restart     string         `yaml:"restart"`
	Profiles    []string       `yaml:"profiles"`
	Labels      any            `yaml:"labels"` // a map, or a list of key=value
	MemLimit    any            `yaml:"mem_limit"`
	CPUs        any            `yaml:"cpus"`
	Scale       int            `yaml:"scale"`
	Secrets     []any          `yaml:"secrets"`
	Configs     []any          `yaml:"configs"`
	Extends     any            `yaml:"extends"`
	Privileged  bool           `yaml:"privileged"`
	NetworkMode string         `yaml:"network_mode"`
	Extra       map[string]any `yaml:",inline"` // everything else (x-*, container_name, ...)
}

// Healthcheck is a service healthcheck.
type Healthcheck struct {
	Test        any    `yaml:"test"` // a string, or ["CMD", ...] / ["CMD-SHELL", "..."] / ["NONE"]
	Interval    string `yaml:"interval"`
	Timeout     string `yaml:"timeout"`
	Retries     int    `yaml:"retries"`
	StartPeriod string `yaml:"start_period"`
	Disable     bool   `yaml:"disable"`
}

// Deploy is the deploy section (replicas and resource limits).
type Deploy struct {
	Replicas  *int `yaml:"replicas"`
	Resources struct {
		Limits struct {
			CPUs   any `yaml:"cpus"`
			Memory any `yaml:"memory"`
		} `yaml:"limits"`
	} `yaml:"resources"`
}

// BuildSpec is the normalised build section.
type BuildSpec struct {
	Context    string
	Dockerfile string
	Args       [][2]string
	Target     string
}

func buildSpec(v any) (*BuildSpec, error) {
	switch b := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &BuildSpec{Context: b}, nil
	case map[string]any:
		out := &BuildSpec{Context: str(b["context"]), Dockerfile: str(b["dockerfile"]), Target: str(b["target"])}
		if out.Context == "" {
			out.Context = "."
		}
		out.Args = pairs(b["args"])
		if _, ok := b["dockerfile_inline"]; ok {
			return nil, fmt.Errorf("build.dockerfile_inline isn't supported: put the Dockerfile in the repo")
		}
		return out, nil
	}
	return nil, fmt.Errorf("unreadable build section")
}

// pairs normalises a map or a KEY=VALUE list into ordered pairs. A list item without "="
// (KEY alone) means "take it from the shell" and gets the value "\x00".
func pairs(v any) [][2]string {
	var out [][2]string
	switch m := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(m) {
			if m[k] == nil {
				out = append(out, [2]string{k, "\x00"})
				continue
			}
			out = append(out, [2]string{k, str(m[k])})
		}
	case []any:
		for _, item := range m {
			s := str(item)
			k, val, ok := strings.Cut(s, "=")
			if !ok {
				val = "\x00"
			}
			out = append(out, [2]string{strings.TrimSpace(k), val})
		}
	}
	return out
}

func list(v any) []string {
	switch l := v.(type) {
	case nil:
		return nil
	case string:
		return []string{l}
	case []any:
		var out []string
		for _, item := range l {
			if m, ok := item.(map[string]any); ok {
				out = append(out, str(m["path"]))
				continue
			}
			out = append(out, str(item))
		}
		return out
	}
	return nil
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// Port is one published or exposed container port.
type Port struct {
	Target    int
	Published bool
	Protocol  string
}

func ports(s *Service) []Port {
	var out []Port
	for _, p := range s.Ports {
		switch v := p.(type) {
		case map[string]any:
			t, _ := strconv.Atoi(str(v["target"]))
			if t > 0 {
				out = append(out, Port{Target: t, Published: true, Protocol: str(v["protocol"])})
			}
		default:
			s := str(v)
			proto := ""
			if i := strings.LastIndex(s, "/"); i >= 0 {
				s, proto = s[:i], s[i+1:]
			}
			// [ip:][host:]container; the container part may be a range.
			parts := strings.Split(s, ":")
			c := parts[len(parts)-1]
			c, _, _ = strings.Cut(c, "-")
			if t, err := strconv.Atoi(c); err == nil {
				out = append(out, Port{Target: t, Published: true, Protocol: proto})
			}
		}
	}
	for _, p := range s.Expose {
		s := str(p)
		s, _, _ = strings.Cut(s, "/")
		s, _, _ = strings.Cut(s, "-")
		if t, err := strconv.Atoi(s); err == nil {
			out = append(out, Port{Target: t})
		}
	}
	return out
}

// dependsOn returns the services a service depends on, with their condition.
func dependsOn(v any) map[string]string {
	out := map[string]string{}
	switch d := v.(type) {
	case []any:
		for _, n := range d {
			out[str(n)] = "service_started"
		}
	case map[string]any:
		for n, c := range d {
			cond := "service_started"
			if m, ok := c.(map[string]any); ok && str(m["condition"]) != "" {
				cond = str(m["condition"])
			}
			out[n] = cond
		}
	}
	return out
}
