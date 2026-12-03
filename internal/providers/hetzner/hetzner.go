// Package hetzner creates Hetzner Cloud servers for PaaSOut: lists server types, makes sure the
// user's SSH key is in the project, creates the server with cloud-init (Docker, firewall, swap)
// and waits until it's running. It reads the token from HCLOUD_TOKEN and never prints it.
// Plain REST, no SDK needed.
//
// API docs followed (Hetzner Cloud API v1):
//   - https://docs.hetzner.cloud/reference/cloud (overview: auth, pagination, label selectors)
//   - https://docs.hetzner.cloud/cloud.spec.json (the OpenAPI spec behind that page):
//     GET /server_types, GET+POST /ssh_keys, GET+POST /servers, GET /servers/{id}
package hetzner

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

// Client is a minimal Hetzner Cloud API client.
type Client struct {
	Token   string
	BaseURL string // default https://api.hetzner.cloud/v1
	HTTP    *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.hetzner.cloud/v1"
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
		return fmt.Errorf("Hetzner Cloud API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return fmt.Errorf("Hetzner Cloud refused the token (%d %s): %s; check it's valid and has Read & Write permission", resp.StatusCode, e.Error.Code, e.Error.Message)
		}
		return fmt.Errorf("Hetzner Cloud API %s %s: %d %s %s", method, path, resp.StatusCode, e.Error.Code, e.Error.Message)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// meta is the pagination block of list responses.
type meta struct {
	Pagination struct {
		NextPage *int `json:"next_page"`
	} `json:"pagination"`
}

// list fetches every page of a list endpoint; page decodes one page and returns its meta.
func (c *Client) list(ctx context.Context, path string, page func(data []byte) (meta, error)) error {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for n := 1; ; {
		var raw json.RawMessage
		if err := c.do(ctx, "GET", fmt.Sprintf("%s%spage=%d&per_page=50", path, sep, n), nil, &raw); err != nil {
			return err
		}
		m, err := page(raw)
		if err != nil {
			return err
		}
		if m.Pagination.NextPage == nil || *m.Pagination.NextPage <= n {
			return nil
		}
		n = *m.Pagination.NextPage
	}
}

// Price is one location's price for a server type, in EUR as decimal strings.
type Price struct {
	Location     string `json:"location"`
	PriceMonthly struct {
		Net   string `json:"net"`
		Gross string `json:"gross"`
	} `json:"price_monthly"`
}

// ServerType is a Hetzner server type.
type ServerType struct {
	ID           int     `json:"id"`
	Name         string  `json:"name"`
	Cores        int     `json:"cores"`
	Memory       float64 `json:"memory"` // GB
	Disk         int     `json:"disk"`   // GB
	Prices       []Price `json:"prices"`
	CPUType      string  `json:"cpu_type"`     // shared or dedicated
	Architecture string  `json:"architecture"` // x86 or arm
	Deprecation  *struct {
		UnavailableAfter string `json:"unavailable_after"`
	} `json:"deprecation"`
	Locations []struct {
		Name        string `json:"name"`
		Available   *bool  `json:"available"`
		Deprecation *struct {
			UnavailableAfter string `json:"unavailable_after"`
		} `json:"deprecation"`
	} `json:"locations"`
}

// ServerTypes lists server types.
func (c *Client) ServerTypes(ctx context.Context) ([]ServerType, error) {
	var all []ServerType
	err := c.list(ctx, "/server_types", func(data []byte) (meta, error) {
		var out struct {
			ServerTypes []ServerType `json:"server_types"`
			Meta        meta         `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		all = append(all, out.ServerTypes...)
		return out.Meta, err
	})
	return all, err
}

// SSHKey is a project SSH key.
type SSHKey struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
}

// Fingerprint is Hetzner's MD5 fingerprint of a public key line (aa:bb:...).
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

// EnsureKey adds the public key to the project unless a key with its fingerprint is there,
// returning its id.
func (c *Client) EnsureKey(ctx context.Context, name, pub string) (int64, error) {
	fp, err := Fingerprint(pub)
	if err != nil {
		return 0, err
	}
	var found *SSHKey
	err = c.list(ctx, "/ssh_keys?fingerprint="+url.QueryEscape(fp), func(data []byte) (meta, error) {
		var out struct {
			SSHKeys []SSHKey `json:"ssh_keys"`
			Meta    meta     `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		for i := range out.SSHKeys {
			if out.SSHKeys[i].Fingerprint == fp && found == nil {
				found = &out.SSHKeys[i]
			}
		}
		return out.Meta, err
	})
	if err != nil {
		return 0, err
	}
	if found != nil {
		return found.ID, nil
	}
	var out struct {
		SSHKey SSHKey `json:"ssh_key"`
	}
	if err := c.do(ctx, "POST", "/ssh_keys", map[string]any{"name": name, "public_key": pub, "labels": map[string]string{"paasout": "true"}}, &out); err != nil {
		return 0, err
	}
	return out.SSHKey.ID, nil
}

// Server is the part of a server PaaSOut uses.
type Server struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	PublicNet struct {
		IPv4 *struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
	} `json:"public_net"`
	ServerType struct {
		Name   string  `json:"name"`
		Memory float64 `json:"memory"`
	} `json:"server_type"`
	Location struct {
		Name string `json:"name"`
	} `json:"location"`
	Labels map[string]string `json:"labels"`
}

// PublicIP returns the server's public IPv4.
func (s Server) PublicIP() string {
	if s.PublicNet.IPv4 == nil {
		return ""
	}
	return s.PublicNet.IPv4.IP
}

// CreateRequest is a server to create.
type CreateRequest struct {
	Name             string            `json:"name"`
	ServerType       string            `json:"server_type"`
	Image            string            `json:"image"`
	Location         string            `json:"location,omitempty"`
	SSHKeys          []int64           `json:"ssh_keys"`
	UserData         string            `json:"user_data"`
	Labels           map[string]string `json:"labels"`
	Networks         []int64           `json:"networks,omitempty"`
	StartAfterCreate bool              `json:"start_after_create"`
}

// FindServer returns a PaaSOut-labelled server by name, so an interrupted apply reuses it.
func (c *Client) FindServer(ctx context.Context, name string) (*Server, error) {
	var found *Server
	q := "/servers?label_selector=paasout&name=" + url.QueryEscape(name)
	err := c.list(ctx, q, func(data []byte) (meta, error) {
		var out struct {
			Servers []Server `json:"servers"`
			Meta    meta     `json:"meta"`
		}
		err := json.Unmarshal(data, &out)
		for i := range out.Servers {
			s := out.Servers[i]
			if _, tagged := s.Labels["paasout"]; tagged && s.Name == name && found == nil {
				found = &s
			}
		}
		return out.Meta, err
	})
	return found, err
}

// CreateServer creates a server.
func (c *Client) CreateServer(ctx context.Context, r CreateRequest) (*Server, error) {
	var out struct {
		Server Server `json:"server"`
	}
	if err := c.do(ctx, "POST", "/servers", r, &out); err != nil {
		return nil, err
	}
	return &out.Server, nil
}

// WaitRunning polls until the server is running with a public IPv4.
func (c *Client) WaitRunning(ctx context.Context, id int64, every time.Duration) (*Server, error) {
	for {
		var out struct {
			Server Server `json:"server"`
		}
		if err := c.do(ctx, "GET", fmt.Sprintf("/servers/%d", id), nil, &out); err != nil {
			return nil, err
		}
		if out.Server.Status == "running" && out.Server.PublicIP() != "" {
			return &out.Server, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("server %d not running in time (status %s)", id, out.Server.Status)
		case <-time.After(every):
		}
	}
}
