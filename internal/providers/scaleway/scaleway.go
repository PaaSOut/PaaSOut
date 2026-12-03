// Package scaleway creates Scaleway Instances for PaaSOut: lists Instance types, makes sure the
// user's SSH key is in the project, creates the Instance with cloud-init (Docker, firewall,
// swap), powers it on and waits until it's running. It reads SCW_SECRET_KEY and
// SCW_DEFAULT_PROJECT_ID and never prints the key. Plain REST, no SDK needed.
//
// API docs followed:
//   - Instances API, https://www.scaleway.com/en/developers/api/instances/ and its OpenAPI
//     schema https://www.scaleway.com/en/developers/api/instance/v1/schema.yml (X-Auth-Token
//     auth, page/per_page with X-Total-Count, GET products/servers, GET+POST servers, GET
//     servers/{id}, PATCH servers/{id}/user_data/{key}, POST servers/{id}/action, POST
//     servers/{id}/private_nics, and the "volumes object" notes on creating an Instance)
//   - IAM API schema, https://www.scaleway.com/en/developers/api/iam/v1alpha1/schema.yml
//     (GET+POST /iam/v1alpha1/ssh-keys, page/page_size with total_count)
package scaleway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Zones are the Instance zones PaaSOut knows (Paris, Amsterdam, Warsaw, Milan).
var Zones = []string{"fr-par-1", "fr-par-2", "fr-par-3", "nl-ams-1", "nl-ams-2", "nl-ams-3", "pl-waw-1", "pl-waw-2", "pl-waw-3", "it-mil-1"}

// Client is a minimal Scaleway API client for one project.
type Client struct {
	SecretKey string
	Project   string
	BaseURL   string // default https://api.scaleway.com
	HTTP      *http.Client
}

// do sends a request. A string body is sent as text/plain, anything else as JSON.
func (c *Client) do(ctx context.Context, method, path string, body, out any) (http.Header, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://api.scaleway.com"
	}
	var rd io.Reader
	ctype := "application/json"
	switch b := body.(type) {
	case nil:
	case string:
		rd, ctype = strings.NewReader(b), "text/plain"
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Auth-Token", c.SecretKey)
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Scaleway API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return nil, fmt.Errorf("Scaleway refused the secret key (%d %s): %s; check it's valid, belongs to the project and its policy allows Instances, SSH keys and Block Storage", resp.StatusCode, e.Type, e.Message)
		}
		return nil, fmt.Errorf("Scaleway API %s %s: %d %s %s", method, path, resp.StatusCode, e.Type, e.Message)
	}
	if out != nil && len(data) > 0 {
		return resp.Header, json.Unmarshal(data, out)
	}
	return resp.Header, nil
}

// pages calls page(n) for n = 1, 2, ... until all X-Total-Count items (or an empty page) are
// read; page returns the response headers and how many items it got.
func pages(page func(n int) (http.Header, int, error)) error {
	seen := 0
	for n := 1; n <= 100; n++ {
		h, got, err := page(n)
		if err != nil {
			return err
		}
		seen += got
		total, err := strconv.Atoi(h.Get("X-Total-Count"))
		if got == 0 || err != nil || seen >= total {
			return nil
		}
	}
	return nil
}

// ServerType is an Instance type in a zone.
type ServerType struct {
	MonthlyPrice      float64 `json:"monthly_price"` // EUR
	NCPUs             int     `json:"ncpus"`
	RAM               int64   `json:"ram"` // bytes
	Arch              string  `json:"arch"`
	EndOfService      bool    `json:"end_of_service"`
	VolumesConstraint struct {
		MinSize int64 `json:"min_size"`
		MaxSize int64 `json:"max_size"`
	} `json:"volumes_constraint"`
}

// ServerTypes lists the Instance types of a zone, by commercial type.
func (c *Client) ServerTypes(ctx context.Context, zone string) (map[string]ServerType, error) {
	all := map[string]ServerType{}
	err := pages(func(n int) (http.Header, int, error) {
		var out struct {
			Servers map[string]ServerType `json:"servers"`
		}
		h, err := c.do(ctx, "GET", fmt.Sprintf("/instance/v1/zones/%s/products/servers?per_page=100&page=%d", url.PathEscape(zone), n), nil, &out)
		for k, v := range out.Servers {
			all[k] = v
		}
		return h, len(out.Servers), err
	})
	return all, err
}

// SSHKey is an IAM SSH key.
type SSHKey struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
	ProjectID string `json:"project_id"`
	Disabled  bool   `json:"disabled"`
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

// EnsureKey adds the public key to the project unless it's there (compared by type and key
// data), returning its id. Instances get the project's keys at boot.
func (c *Client) EnsureKey(ctx context.Context, name, pub string) (string, error) {
	want, err := keyBody(pub)
	if err != nil {
		return "", err
	}
	found := ""
	seen := 0
	for n := 1; n <= 100 && found == ""; n++ {
		var out struct {
			SSHKeys    []SSHKey `json:"ssh_keys"`
			TotalCount int      `json:"total_count"`
		}
		if _, err := c.do(ctx, "GET", fmt.Sprintf("/iam/v1alpha1/ssh-keys?project_id=%s&page=%d&page_size=100", url.QueryEscape(c.Project), n), nil, &out); err != nil {
			return "", err
		}
		for _, k := range out.SSHKeys {
			if b, _ := keyBody(k.PublicKey); b == want && !k.Disabled && found == "" {
				found = k.ID
			}
		}
		seen += len(out.SSHKeys)
		if len(out.SSHKeys) == 0 || seen >= out.TotalCount {
			break
		}
	}
	if found != "" {
		return found, nil
	}
	var out SSHKey
	if _, err := c.do(ctx, "POST", "/iam/v1alpha1/ssh-keys", map[string]string{"name": name, "public_key": want, "project_id": c.Project}, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// IP is a public IP of an Instance.
type IP struct {
	Address string `json:"address"`
	Family  string `json:"family"` // inet or inet6
}

// Server is the part of an Instance PaaSOut uses.
type Server struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	State          string   `json:"state"` // running, stopped, starting, ...
	CommercialType string   `json:"commercial_type"`
	Tags           []string `json:"tags"`
	Zone           string   `json:"zone"`
	PublicIPs      []IP     `json:"public_ips"`
	PublicIP       *IP      `json:"public_ip"` // deprecated in favour of public_ips
}

// IPv4 returns the Instance's public IPv4.
func (s Server) IPv4() string {
	for _, ip := range s.PublicIPs {
		if ip.Family == "inet" || (ip.Family == "" && !strings.Contains(ip.Address, ":")) {
			return ip.Address
		}
	}
	if s.PublicIP != nil && !strings.Contains(s.PublicIP.Address, ":") {
		return s.PublicIP.Address
	}
	return ""
}

// Volume is a volume to create with an Instance.
type Volume struct {
	Size       int64  `json:"size"` // bytes
	VolumeType string `json:"volume_type"`
}

// CreateRequest is an Instance to create.
type CreateRequest struct {
	Name              string            `json:"name"`
	CommercialType    string            `json:"commercial_type"`
	Image             string            `json:"image"`
	Project           string            `json:"project"`
	Tags              []string          `json:"tags"`
	DynamicIPRequired bool              `json:"dynamic_ip_required"`
	Volumes           map[string]Volume `json:"volumes"`
}

// FindServer returns a PaaSOut-tagged Instance of the project by name in a zone.
func (c *Client) FindServer(ctx context.Context, zone, name string) (*Server, error) {
	var found *Server
	err := pages(func(n int) (http.Header, int, error) {
		var out struct {
			Servers []Server `json:"servers"`
		}
		q := url.Values{"project": {c.Project}, "tags": {"paasout"}, "name": {name}, "per_page": {"100"}, "page": {strconv.Itoa(n)}}
		h, err := c.do(ctx, "GET", "/instance/v1/zones/"+url.PathEscape(zone)+"/servers?"+q.Encode(), nil, &out)
		for i := range out.Servers {
			s := out.Servers[i]
			if s.Name == name && contains(s.Tags, "paasout") && found == nil {
				found = &s
			}
		}
		return h, len(out.Servers), err
	})
	return found, err
}

// CreateServer creates a stopped Instance.
func (c *Client) CreateServer(ctx context.Context, zone string, r CreateRequest) (*Server, error) {
	var out struct {
		Server Server `json:"server"`
	}
	if _, err := c.do(ctx, "POST", "/instance/v1/zones/"+url.PathEscape(zone)+"/servers", r, &out); err != nil {
		return nil, err
	}
	return &out.Server, nil
}

// SetUserData sets an Instance's user data key (cloud-init reads "cloud-init").
func (c *Client) SetUserData(ctx context.Context, zone, id, key, value string) error {
	_, err := c.do(ctx, "PATCH", fmt.Sprintf("/instance/v1/zones/%s/servers/%s/user_data/%s", url.PathEscape(zone), url.PathEscape(id), url.PathEscape(key)), value, nil)
	return err
}

// AttachPrivateNetwork adds a private NIC on a Private Network.
func (c *Client) AttachPrivateNetwork(ctx context.Context, zone, id, network string) error {
	_, err := c.do(ctx, "POST", fmt.Sprintf("/instance/v1/zones/%s/servers/%s/private_nics", url.PathEscape(zone), url.PathEscape(id)),
		map[string]string{"private_network_id": network}, nil)
	return err
}

// Action runs a server action such as poweron.
func (c *Client) Action(ctx context.Context, zone, id, action string) error {
	_, err := c.do(ctx, "POST", fmt.Sprintf("/instance/v1/zones/%s/servers/%s/action", url.PathEscape(zone), url.PathEscape(id)),
		map[string]string{"action": action}, nil)
	return err
}

// Delete deletes a stopped Instance (its block storage volume stays).
func (c *Client) Delete(ctx context.Context, zone, id string) error {
	_, err := c.do(ctx, "DELETE", fmt.Sprintf("/instance/v1/zones/%s/servers/%s", url.PathEscape(zone), url.PathEscape(id)), nil, nil)
	return err
}

// Get returns an Instance.
func (c *Client) Get(ctx context.Context, zone, id string) (*Server, error) {
	var out struct {
		Server Server `json:"server"`
	}
	if _, err := c.do(ctx, "GET", fmt.Sprintf("/instance/v1/zones/%s/servers/%s", url.PathEscape(zone), url.PathEscape(id)), nil, &out); err != nil {
		return nil, err
	}
	return &out.Server, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
