// Package fly reads Fly.io apps: from a fly.toml in a repo (with the code's git remote), and
// from the Machines API (fly:<app>), which gives the deployed image, env, services, sizes and
// secret names (never values: Fly only returns them to the app's own Machines).
//
// Docs followed:
//   - fly.toml: https://fly.io/docs/reference/configuration/
//   - Machines API: https://fly.io/docs/machines/api/ (base https://api.machines.dev, paths under /v1),
//     https://fly.io/docs/machines/api/machines-resource/, https://fly.io/docs/machines/api/apps-resource/
//   - Secrets: https://docs.fly.io/api/machines/secrets/list-app-secrets-belonging-to-an-app.md
//   - Private networking: https://fly.io/docs/networking/private-networking/
//   - Runtime env vars: https://fly.io/docs/machines/runtime-environment/
package fly

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config is fly.toml. Fields with several documented forms are kept as any and normalised.
type Config struct {
	App            string            `json:"app"`
	PrimaryRegion  string            `json:"primary_region"`
	KillSignal     string            `json:"kill_signal"`
	KillTimeout    any               `json:"kill_timeout"`
	SwapSizeMB     int               `json:"swap_size_mb"`
	ConsoleCommand string            `json:"console_command"`
	Build          *Build            `json:"build"`
	Env            map[string]any    `json:"env"`
	HTTPService    *HTTPService      `json:"http_service"`
	Services       []Service         `json:"services"`
	Processes      map[string]string `json:"processes"`
	Deploy         *Deploy           `json:"deploy"`
	Mounts         any               `json:"mounts"` // [mounts] or [[mounts]]
	VM             any               `json:"vm"`     // [vm] or [[vm]]
	Checks         map[string]Check  `json:"checks"`
	Statics        []map[string]any  `json:"statics"`
	Metrics        any               `json:"metrics"`
	Restart        any               `json:"restart"`
	Files          any               `json:"files"`
	Experimental   map[string]any    `json:"experimental"`
}

// Build is [build].
type Build struct {
	Image       string            `json:"image"`
	Dockerfile  string            `json:"dockerfile"`
	Builder     string            `json:"builder"`
	Buildpacks  []string          `json:"buildpacks"`
	BuildTarget string            `json:"build-target"`
	Args        map[string]string `json:"args"`
	Ignorefile  string            `json:"ignorefile"`
}

// HTTPService is [http_service].
type HTTPService struct {
	InternalPort       int         `json:"internal_port"`
	ForceHTTPS         bool        `json:"force_https"`
	AutoStopMachines   any         `json:"auto_stop_machines"` // "off" | "stop" | "suspend" (bool accepted by older configs)
	AutoStartMachines  *bool       `json:"auto_start_machines"`
	MinMachinesRunning *int        `json:"min_machines_running"`
	Processes          []string    `json:"processes"`
	Checks             []HTTPCheck `json:"checks"`
}

// Service is one [[services]] entry.
type Service struct {
	Protocol           string      `json:"protocol"`
	InternalPort       int         `json:"internal_port"`
	Processes          []string    `json:"processes"`
	Ports              []Port      `json:"ports"`
	AutoStopMachines   any         `json:"auto_stop_machines"`
	AutoStartMachines  *bool       `json:"auto_start_machines"`
	MinMachinesRunning *int        `json:"min_machines_running"`
	HTTPChecks         []HTTPCheck `json:"http_checks"`
	TCPChecks          []HTTPCheck `json:"tcp_checks"`
}

// Port is one [[services.ports]] entry.
type Port struct {
	Port       int      `json:"port"`
	Handlers   []string `json:"handlers"`
	ForceHTTPS bool     `json:"force_https"`
}

// HTTPCheck is an http_service or services check. Durations are strings ("10s") or, without a
// unit, milliseconds.
type HTTPCheck struct {
	GracePeriod any    `json:"grace_period"`
	Interval    any    `json:"interval"`
	Timeout     any    `json:"timeout"`
	Method      string `json:"method"`
	Path        string `json:"path"`
}

// Check is a top-level [checks.<name>] entry.
type Check struct {
	Type        string   `json:"type"`
	Port        int      `json:"port"`
	Path        string   `json:"path"`
	Interval    any      `json:"interval"`
	Timeout     any      `json:"timeout"`
	GracePeriod any      `json:"grace_period"`
	Processes   []string `json:"processes"`
}

// Deploy is [deploy].
type Deploy struct {
	ReleaseCommand string `json:"release_command"`
	Strategy       string `json:"strategy"`
}

// Mount is one [[mounts]] entry.
type Mount struct {
	Source      string   `json:"source"`
	Destination string   `json:"destination"`
	Processes   []string `json:"processes"`
}

// VM is one [[vm]] entry.
type VM struct {
	Size      string   `json:"size"`
	Memory    any      `json:"memory"` // "1gb", "512mb" or an integer (MB)
	MemoryMB  int      `json:"memory_mb"`
	CPUs      int      `json:"cpus"`
	CPUKind   string   `json:"cpu_kind"`
	Processes []string `json:"processes"`
}

// tableList normalises a section written as [x] (one table) or [[x]] (an array of tables).
func tableList[T any](v any) ([]T, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var many []T
	if err := json.Unmarshal(b, &many); err == nil {
		return many, nil
	}
	var one T
	if err := json.Unmarshal(b, &one); err != nil {
		return nil, err
	}
	return []T{one}, nil
}

var memRe = regexp.MustCompile(`(?i)^\s*([\d.]+)\s*(gb|g|mb|m|)\s*$`)

// MemoryMB parses a fly.toml memory value ("1gb", "512mb", "2048", 1024).
func MemoryMB(v any) int {
	switch m := v.(type) {
	case nil:
		return 0
	case float64:
		return int(m)
	case int64:
		return int(m)
	case int:
		return m
	case string:
		p := memRe.FindStringSubmatch(m)
		if p == nil {
			return 0
		}
		n, _ := strconv.ParseFloat(p[1], 64)
		if strings.HasPrefix(strings.ToLower(p[2]), "g") {
			return int(n * 1024)
		}
		return int(n)
	}
	return 0
}

// sizes are Fly's preset Machine sizes (as listed by `fly platform vm-sizes`): base memory MB and CPUs.
var sizes = map[string][2]float64{
	"shared-cpu-1x": {256, 1}, "shared-cpu-2x": {512, 2}, "shared-cpu-4x": {1024, 4}, "shared-cpu-8x": {2048, 8},
	"performance-1x": {2048, 1}, "performance-2x": {4096, 2}, "performance-4x": {8192, 4},
	"performance-8x": {16384, 8}, "performance-16x": {32768, 16},
}

// seconds parses a check duration: a Go duration string ("10s", "1m") or milliseconds.
func seconds(v any) int {
	switch d := v.(type) {
	case string:
		if p, err := time.ParseDuration(d); err == nil {
			return int(p.Seconds())
		}
		if n, err := strconv.Atoi(d); err == nil {
			return n / 1000
		}
	case float64:
		return int(d) / 1000
	case int64:
		return int(d) / 1000
	}
	return 0
}

// autoStop normalises auto_stop_machines / autostop: "" when off.
func autoStop(v any) string {
	switch a := v.(type) {
	case bool:
		if a {
			return "stop"
		}
	case string:
		if a != "" && a != "off" && a != "false" {
			return a
		}
	}
	return ""
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	return fmt.Sprint(v)
}
