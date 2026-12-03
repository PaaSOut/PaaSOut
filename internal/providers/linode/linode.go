// Package linode creates Akamai (Linode) compute instances for PaaSOut: lists types, creates
// the instance with the user's SSH key and cloud-init (Docker, firewall, swap) and waits until
// it's running. It reads the token from LINODE_TOKEN and never prints it, nor the random root
// password Linode requires. Plain REST, no SDK needed.
//
// API docs followed (Linode API v4), read from the OpenAPI spec that generates
// https://techdocs.akamai.com/linode-api/reference/api, i.e.
// https://raw.githubusercontent.com/linode/linode-api-openapi/main/openapi.json:
// GET /linode/types, GET+POST /linode/instances (X-Filter, page/page_size/pages, root_pass,
// authorized_keys, metadata.user_data, interfaces), GET /linode/instances/{linodeId}.
package linode

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"time"
)

// Client is a minimal Linode API client.
type Client struct {
	Token   string
	BaseURL string // default https://api.linode.com/v4
	HTTP    *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, filter, body, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.linode.com/v4"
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
	if filter != nil {
		f, _ := json.Marshal(filter)
		req.Header.Set("X-Filter", string(f))
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Linode API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Errors []struct {
				Field  string `json:"field"`
				Reason string `json:"reason"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(data, &e)
		var reasons []string
		for _, x := range e.Errors {
			if x.Field != "" {
				reasons = append(reasons, x.Field+": "+x.Reason)
			} else {
				reasons = append(reasons, x.Reason)
			}
		}
		msg := strings.Join(reasons, "; ")
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return fmt.Errorf("Linode refused the token (%d): %s; check it's valid and has Linodes read/write scope", resp.StatusCode, msg)
		}
		return fmt.Errorf("Linode API %s %s: %d %s", method, path, resp.StatusCode, msg)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// list fetches every page of a list endpoint; page decodes one page and returns its page count.
func (c *Client) list(ctx context.Context, path string, filter any, page func(data []byte) (pages int, err error)) error {
	for n := 1; n <= 100; n++ {
		var raw json.RawMessage
		if err := c.do(ctx, "GET", fmt.Sprintf("%s?page=%d&page_size=500", path, n), filter, nil, &raw); err != nil {
			return err
		}
		pages, err := page(raw)
		if err != nil {
			return err
		}
		if n >= pages {
			return nil
		}
	}
	return fmt.Errorf("Linode API %s: too many pages", path)
}

// Type is a Linode instance type.
type Type struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Class  string `json:"class"` // nanode, standard, dedicated, highmem, premium, gpu
	Memory int    `json:"memory"`
	VCPUs  int    `json:"vcpus"`
	Disk   int    `json:"disk"` // MB
	Price  struct {
		Monthly float64 `json:"monthly"`
	} `json:"price"`
	Successor *string `json:"successor"`
}

// Types lists instance types.
func (c *Client) Types(ctx context.Context) ([]Type, error) {
	var all []Type
	err := c.list(ctx, "/linode/types", nil, func(data []byte) (int, error) {
		var out struct {
			Data  []Type `json:"data"`
			Pages int    `json:"pages"`
		}
		err := json.Unmarshal(data, &out)
		all = append(all, out.Data...)
		return out.Pages, err
	})
	return all, err
}

// Instance is the part of a Linode PaaSOut uses.
type Instance struct {
	ID     int      `json:"id"`
	Label  string   `json:"label"`
	Status string   `json:"status"` // provisioning, booting, running, offline, ...
	IPv4   []string `json:"ipv4"`
	Region string   `json:"region"`
	Type   string   `json:"type"`
	Tags   []string `json:"tags"`
	Specs  struct {
		Memory int `json:"memory"`
	} `json:"specs"`
}

// PublicIP returns the instance's first public IPv4 (Linode lists private 192.168.x ones too).
func (in Instance) PublicIP() string {
	for _, a := range in.IPv4 {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil && !ip.IsPrivate() {
			return a
		}
	}
	return ""
}

// Interface is a legacy configuration interface, used to join a VPC subnet.
type Interface struct {
	Purpose  string `json:"purpose"`
	SubnetID int    `json:"subnet_id,omitempty"`
}

// CreateRequest is a Linode to create. RootPass is required by Linode and never logged.
type CreateRequest struct {
	Label               string      `json:"label"`
	Region              string      `json:"region"`
	Type                string      `json:"type"`
	Image               string      `json:"image"`
	RootPass            string      `json:"root_pass"`
	AuthorizedKeys      []string    `json:"authorized_keys"`
	Metadata            Metadata    `json:"metadata"`
	Tags                []string    `json:"tags"`
	Booted              bool        `json:"booted"`
	BackupsEnabled      bool        `json:"backups_enabled"`
	InterfaceGeneration string      `json:"interface_generation,omitempty"`
	Interfaces          []Interface `json:"interfaces,omitempty"`
}

// Metadata carries cloud-init user data, base64-encoded.
type Metadata struct {
	UserData string `json:"user_data"`
}

// FindInstance returns a PaaSOut-tagged Linode by label, so an interrupted apply reuses it.
func (c *Client) FindInstance(ctx context.Context, label string) (*Instance, error) {
	var found *Instance
	err := c.list(ctx, "/linode/instances", map[string]string{"label": label}, func(data []byte) (int, error) {
		var out struct {
			Data  []Instance `json:"data"`
			Pages int        `json:"pages"`
		}
		err := json.Unmarshal(data, &out)
		for i := range out.Data {
			in := out.Data[i]
			if in.Label == label && contains(in.Tags, "paasout") && found == nil {
				found = &in
			}
		}
		return out.Pages, err
	})
	return found, err
}

// CreateInstance creates a Linode.
func (c *Client) CreateInstance(ctx context.Context, r CreateRequest) (*Instance, error) {
	var out Instance
	if err := c.do(ctx, "POST", "/linode/instances", nil, r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WaitRunning polls until the Linode is running with a public IPv4.
func (c *Client) WaitRunning(ctx context.Context, id int, every time.Duration) (*Instance, error) {
	for {
		var out Instance
		if err := c.do(ctx, "GET", fmt.Sprintf("/linode/instances/%d", id), nil, nil, &out); err != nil {
			return nil, err
		}
		if out.Status == "running" && out.PublicIP() != "" {
			return &out, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("Linode %d not running in time (status %s)", id, out.Status)
		case <-time.After(every):
		}
	}
}

// RootPassword returns a random 40-character password with upper, lower, digit and symbol
// characters, strong enough for Linode's password check. PaaSOut never uses or shows it: the
// server is reached with the SSH key.
func RootPassword() (string, error) {
	sets := []string{"ABCDEFGHJKLMNPQRSTUVWXYZ", "abcdefghijkmnopqrstuvwxyz", "23456789", "-_.,:+=@%"}
	all := strings.Join(sets, "")
	pick := func(s string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(s))))
		if err != nil {
			return 0, err
		}
		return s[n.Int64()], nil
	}
	b := make([]byte, 40)
	for i := range b {
		set := all
		if i < len(sets) {
			set = sets[i] // one of each class
		}
		c, err := pick(set)
		if err != nil {
			return "", err
		}
		b[i] = c
	}
	// Shuffle so the guaranteed classes aren't always first.
	for i := len(b) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		b[i], b[j.Int64()] = b[j.Int64()], b[i]
	}
	return string(b), nil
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

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
