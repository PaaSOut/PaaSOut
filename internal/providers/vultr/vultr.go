// Package vultr creates Vultr instances for PaaSOut: lists plans, makes sure the user's SSH key
// is on the account, creates the instance with cloud-init (Docker, firewall, swap) and waits
// until it's running. It reads the API key from VULTR_API_KEY and never prints it.
// Plain REST, no SDK needed.
//
// API docs followed (Vultr API v2):
//   - https://www.vultr.com/api/ (the reference: Bearer auth, cursor pagination with per_page
//     and meta.links.next, /v2/plans, /v2/os, /v2/ssh-keys, /v2/instances). It refuses
//     automated fetches, so field names were confirmed from the source of Vultr's official Go
//     client, https://github.com/vultr/govultr: plan.go, os.go, ssh_key.go, instance.go,
//     listOptions.go, meta.go.
package vultr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a minimal Vultr API client.
type Client struct {
	Token   string
	BaseURL string // default https://api.vultr.com
	HTTP    *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.vultr.com"
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Vultr API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return fmt.Errorf("Vultr refused the API key (%d): %s; check it's valid, the API is enabled and your IP is in its access control list", resp.StatusCode, e.Error)
		}
		return fmt.Errorf("Vultr API %s %s: %d %s", method, path, resp.StatusCode, e.Error)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// meta is the pagination block of list responses.
type meta struct {
	Total int `json:"total"`
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

// list fetches every page of a list endpoint, following meta.links.next cursors.
func (c *Client) list(ctx context.Context, path string, page func(data []byte) (meta, error)) error {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	cursor := ""
	for i := 0; i < 100; i++ {
		p := path + sep + "per_page=500"
		if cursor != "" {
			p += "&cursor=" + url.QueryEscape(cursor)
		}
		var raw json.RawMessage
		if err := c.do(ctx, "GET", p, nil, &raw); err != nil {
			return err
		}
		m, err := page(raw)
		if err != nil {
			return err
		}
		if m.Links.Next == "" || m.Links.Next == cursor {
			return nil
		}
		cursor = m.Links.Next
	}
	return fmt.Errorf("Vultr API %s: too many pages", path)
}

// Plan is a Vultr plan.
type Plan struct {
	ID          string   `json:"id"`
	VCPUCount   int      `json:"vcpu_count"`
	RAM         int      `json:"ram"`  // MB
	Disk        int      `json:"disk"` // GB
	MonthlyCost float64  `json:"monthly_cost"`
	Type        string   `json:"type"`
	Locations   []string `json:"locations"`
}

// Plans lists plans.
func (c *Client) Plans(ctx context.Context) ([]Plan, error) {
	var all []Plan
	err := c.list(ctx, "/v2/plans", func(data []byte) (meta, error) {
		var out struct {
			Plans []Plan `json:"plans"`
			Meta  meta   `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		all = append(all, out.Plans...)
		return out.Meta, err
	})
	return all, err
}

// OS is an operating system image.
type OS struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Arch   string `json:"arch"`
	Family string `json:"family"`
}

// UbuntuNobleOSID is "Ubuntu 24.04 LTS x64", used if the OS list doesn't name it.
const UbuntuNobleOSID = 2284

// UbuntuOSID looks up the os_id of Ubuntu 24.04 LTS x64.
func (c *Client) UbuntuOSID(ctx context.Context) (int, error) {
	id := 0
	err := c.list(ctx, "/v2/os", func(data []byte) (meta, error) {
		var out struct {
			OS   []OS `json:"os"`
			Meta meta `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		for _, o := range out.OS {
			if id == 0 && o.Family == "ubuntu" && o.Arch == "x64" && strings.Contains(o.Name, "24.04") {
				id = o.ID
			}
		}
		return out.Meta, err
	})
	if err != nil {
		return 0, err
	}
	if id == 0 {
		id = UbuntuNobleOSID
	}
	return id, nil
}

// SSHKey is an account SSH key.
type SSHKey struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	SSHKey string `json:"ssh_key"`
}

// keyBody is the "type base64" part of a public key line, without the comment.
func keyBody(pub string) (string, error) {
	f := strings.Fields(pub)
	if len(f) < 2 {
		return "", fmt.Errorf("not an SSH public key")
	}
	if _, err := base64.StdEncoding.DecodeString(f[1]); err != nil {
		return "", fmt.Errorf("not an SSH public key: %w", err)
	}
	return f[0] + " " + f[1], nil
}

// EnsureKey adds the public key to the account unless it's there (Vultr has no fingerprint
// lookup, so keys are compared by type and key data), returning its id.
func (c *Client) EnsureKey(ctx context.Context, name, pub string) (string, error) {
	want, err := keyBody(pub)
	if err != nil {
		return "", err
	}
	found := ""
	err = c.list(ctx, "/v2/ssh-keys", func(data []byte) (meta, error) {
		var out struct {
			SSHKeys []SSHKey `json:"ssh_keys"`
			Meta    meta     `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		for _, k := range out.SSHKeys {
			if b, _ := keyBody(k.SSHKey); b == want && found == "" {
				found = k.ID
			}
		}
		return out.Meta, err
	})
	if err != nil || found != "" {
		return found, err
	}
	var out struct {
		SSHKey SSHKey `json:"ssh_key"`
	}
	if err := c.do(ctx, "POST", "/v2/ssh-keys", map[string]string{"name": name, "ssh_key": pub}, &out); err != nil {
		return "", err
	}
	return out.SSHKey.ID, nil
}

// Instance is the part of an instance PaaSOut uses.
type Instance struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Status       string   `json:"status"`       // pending, active, suspended, resizing
	PowerStatus  string   `json:"power_status"` // running, stopped
	ServerStatus string   `json:"server_status"`
	MainIP       string   `json:"main_ip"`
	Region       string   `json:"region"`
	Plan         string   `json:"plan"`
	RAM          int      `json:"ram"`
	Tags         []string `json:"tags"`
}

// PublicIP returns the instance's public IPv4 ("" until assigned; Vultr reports 0.0.0.0).
func (i Instance) PublicIP() string {
	if i.MainIP == "0.0.0.0" {
		return ""
	}
	return i.MainIP
}

// CreateRequest is an instance to create. UserData must be base64.
type CreateRequest struct {
	Region    string   `json:"region"`
	Plan      string   `json:"plan"`
	OSID      int      `json:"os_id"`
	Label     string   `json:"label"`
	Hostname  string   `json:"hostname"`
	SSHKeyIDs []string `json:"sshkey_id"`
	UserData  string   `json:"user_data"`
	Tags      []string `json:"tags"`
	Backups   string   `json:"backups"`
	AttachVPC []string `json:"attach_vpc,omitempty"`
}

// FindInstance returns a PaaSOut-tagged instance by label, so an interrupted apply reuses it.
func (c *Client) FindInstance(ctx context.Context, name string) (*Instance, error) {
	var found *Instance
	err := c.list(ctx, "/v2/instances?tag=paasout&label="+url.QueryEscape(name), func(data []byte) (meta, error) {
		var out struct {
			Instances []Instance `json:"instances"`
			Meta      meta       `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		for i := range out.Instances {
			in := out.Instances[i]
			if in.Label == name && contains(in.Tags, "paasout") && found == nil {
				found = &in
			}
		}
		return out.Meta, err
	})
	return found, err
}

// CreateInstance creates an instance.
func (c *Client) CreateInstance(ctx context.Context, r CreateRequest) (*Instance, error) {
	var out struct {
		Instance Instance `json:"instance"`
	}
	if err := c.do(ctx, "POST", "/v2/instances", r, &out); err != nil {
		return nil, err
	}
	return &out.Instance, nil
}

// WaitActive polls until the instance is active and running with a public IPv4.
func (c *Client) WaitActive(ctx context.Context, id string, every time.Duration) (*Instance, error) {
	for {
		var out struct {
			Instance Instance `json:"instance"`
		}
		if err := c.do(ctx, "GET", "/v2/instances/"+url.PathEscape(id), nil, &out); err != nil {
			return nil, err
		}
		in := out.Instance
		if in.Status == "active" && in.PowerStatus == "running" && in.PublicIP() != "" {
			return &in, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("instance %s not active in time (status %s, %s)", id, in.Status, in.PowerStatus)
		case <-time.After(every):
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
