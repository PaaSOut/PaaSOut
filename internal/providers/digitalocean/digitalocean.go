// Package digitalocean creates droplets for PaaSOut: lists sizes, makes sure the user's SSH
// key is on the account, creates the droplet with cloud-init (Docker, firewall, swap) and
// waits until it's ready. It reads the token from DIGITALOCEAN_TOKEN and never prints it.
// Plain REST, no SDK needed.
package digitalocean

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a minimal DigitalOcean API client.
type Client struct {
	Token   string
	BaseURL string // default https://api.digitalocean.com
	HTTP    *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.digitalocean.com"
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
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("DigitalOcean API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return fmt.Errorf("DigitalOcean refused the token (%d %s): %s; check it's valid and has the scopes PaaSOut needs", resp.StatusCode, e.ID, e.Message)
		}
		return fmt.Errorf("DigitalOcean API %s %s: %d %s", method, path, resp.StatusCode, e.Message)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Size is a droplet size.
type Size struct {
	Slug         string   `json:"slug"`
	MemoryMB     int      `json:"memory"`
	VCPUs        int      `json:"vcpus"`
	DiskGB       int      `json:"disk"`
	PriceMonthly float64  `json:"price_monthly"`
	Regions      []string `json:"regions"`
	Available    bool     `json:"available"`
	Description  string   `json:"description"`
}

// Sizes lists droplet sizes.
func (c *Client) Sizes(ctx context.Context) ([]Size, error) {
	var out struct {
		Sizes []Size `json:"sizes"`
	}
	err := c.do(ctx, "GET", "/v2/sizes?per_page=200", nil, &out)
	return out.Sizes, err
}

// SSHKey is an account SSH key.
type SSHKey struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key,omitempty"`
}

// Fingerprint is DigitalOcean's MD5 fingerprint of a public key line.
func Fingerprint(pub string) (string, error) {
	fields := strings.Fields(pub)
	if len(fields) < 2 {
		return "", fmt.Errorf("not an SSH public key")
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", fmt.Errorf("not an SSH public key: %w", err)
	}
	sum := md5.Sum(blob)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return strings.Join(parts, ":"), nil
}

// FindKey returns the account key with the fingerprint, if present.
func (c *Client) FindKey(ctx context.Context, fingerprint string) (*SSHKey, error) {
	var out struct {
		SSHKey SSHKey `json:"ssh_key"`
	}
	err := c.do(ctx, "GET", "/v2/account/keys/"+url.PathEscape(fingerprint), nil, &out)
	if err != nil {
		if strings.Contains(err.Error(), ": 404") {
			return nil, nil
		}
		return nil, err
	}
	return &out.SSHKey, nil
}

// EnsureKey adds the public key to the account unless it's there, returning its id.
func (c *Client) EnsureKey(ctx context.Context, name, pub string) (int, error) {
	fp, err := Fingerprint(pub)
	if err != nil {
		return 0, err
	}
	if k, err := c.FindKey(ctx, fp); err != nil {
		return 0, err
	} else if k != nil {
		return k.ID, nil
	}
	var out struct {
		SSHKey SSHKey `json:"ssh_key"`
	}
	if err := c.do(ctx, "POST", "/v2/account/keys", map[string]string{"name": name, "public_key": pub}, &out); err != nil {
		return 0, err
	}
	return out.SSHKey.ID, nil
}

// Droplet is the part of a droplet PaaSOut uses.
type Droplet struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	MemoryMB int    `json:"memory"`
	Region   struct {
		Slug string `json:"slug"`
	} `json:"region"`
	SizeSlug string `json:"size_slug"`
	Networks struct {
		V4 []struct {
			IPAddress string `json:"ip_address"`
			Type      string `json:"type"`
		} `json:"v4"`
	} `json:"networks"`
}

// PublicIP returns the droplet's public IPv4.
func (d Droplet) PublicIP() string {
	for _, n := range d.Networks.V4 {
		if n.Type == "public" {
			return n.IPAddress
		}
	}
	return ""
}

// CreateRequest is a droplet to create.
type CreateRequest struct {
	Name       string   `json:"name"`
	Region     string   `json:"region"`
	Size       string   `json:"size"`
	Image      string   `json:"image"`
	SSHKeys    []int    `json:"ssh_keys"`
	UserData   string   `json:"user_data"`
	Tags       []string `json:"tags"`
	VPCUUID    string   `json:"vpc_uuid,omitempty"`
	Monitoring bool     `json:"monitoring"`
	Backups    bool     `json:"backups"`
}

// FindDroplet returns a PaaSOut-tagged droplet by name, so an interrupted apply reuses it.
func (c *Client) FindDroplet(ctx context.Context, name string) (*Droplet, error) {
	var out struct {
		Droplets []Droplet `json:"droplets"`
	}
	if err := c.do(ctx, "GET", "/v2/droplets?tag_name=paasout&per_page=200", nil, &out); err != nil {
		return nil, err
	}
	for i := range out.Droplets {
		if out.Droplets[i].Name == name {
			return &out.Droplets[i], nil
		}
	}
	return nil, nil
}

// CreateDroplet creates a droplet.
func (c *Client) CreateDroplet(ctx context.Context, r CreateRequest) (*Droplet, error) {
	var out struct {
		Droplet Droplet `json:"droplet"`
	}
	if err := c.do(ctx, "POST", "/v2/droplets", r, &out); err != nil {
		return nil, err
	}
	return &out.Droplet, nil
}

// WaitActive polls until the droplet is active with a public IP.
func (c *Client) WaitActive(ctx context.Context, id int, every time.Duration) (*Droplet, error) {
	for {
		var out struct {
			Droplet Droplet `json:"droplet"`
		}
		if err := c.do(ctx, "GET", fmt.Sprintf("/v2/droplets/%d", id), nil, &out); err != nil {
			return nil, err
		}
		if out.Droplet.Status == "active" && out.Droplet.PublicIP() != "" {
			return &out.Droplet, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("droplet %d not active in time (status %s)", id, out.Droplet.Status)
		case <-time.After(every):
		}
	}
}
