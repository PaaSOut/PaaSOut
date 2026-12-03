// Package lightsail creates Amazon Lightsail instances for PaaSOut: lists bundles, imports the
// user's SSH key, creates an Ubuntu 24.04 instance with a first-boot launch script (Docker,
// firewall, swap), opens ports 80 and 443 and waits until it's running. It reads
// AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, optional AWS_SESSION_TOKEN and AWS_REGION, and
// never prints them. No AWS SDK: requests are plain JSON over HTTPS, signed with SigV4
// (sigv4.go), to keep the binary small.
//
// API docs followed (Lightsail API 2016-11-28, AWS JSON 1.1 protocol):
//   - https://docs.aws.amazon.com/lightsail/2016-11-28/api-reference/API_CreateInstances.html
//   - https://docs.aws.amazon.com/lightsail/2016-11-28/api-reference/API_Instance.html
//   - https://docs.aws.amazon.com/lightsail/2016-11-28/api-reference/API_Bundle.html
//   - https://docs.aws.amazon.com/lightsail/2016-11-28/api-reference/CommonParameters.html
//   - https://docs.aws.amazon.com/lightsail/latest/userguide/lightsail-how-to-configure-server-additional-data-shell-script.html
//   - AWS's machine-readable model of the same API, used for exact member names, the
//     X-Amz-Target prefix (Lightsail_20161128) and JSON version: botocore's
//     data/lightsail/2016-11-28/service-2.json (GetBundles, GetKeyPairs, ImportKeyPair,
//     GetInstances, GetInstance, CreateInstances, OpenInstancePublicPorts)
//   - SigV4: https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html
package lightsail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is a minimal Lightsail API client for one AWS account. Each call names its region:
// Lightsail resources, key pairs included, are regional.
type Client struct {
	Creds   Credentials
	BaseURL string // default https://lightsail.<region>.amazonaws.com
	HTTP    *http.Client
	now     func() time.Time
}

// APIError is an error response from Lightsail.
type APIError struct {
	Status  int
	Type    string // e.g. NotFoundException
	Message string
}

func (e *APIError) Error() string {
	switch e.Type {
	case "UnrecognizedClientException", "InvalidSignatureException", "AccessDeniedException", "UnauthenticatedException",
		"ExpiredTokenException", "InvalidClientTokenId", "MissingAuthenticationTokenException":
		return fmt.Sprintf("AWS refused the credentials (%s): %s; check AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY and that the IAM policy allows PaaSOut's Lightsail actions", e.Type, e.Message)
	}
	return fmt.Sprintf("Lightsail API: %d %s: %s", e.Status, e.Type, e.Message)
}

func (c *Client) call(ctx context.Context, region, op string, in, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://lightsail." + region + ".amazonaws.com"
	}
	if in == nil {
		in = struct{}{}
	}
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "Lightsail_20161128."+op)
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	sign(req, body, c.Creds, region, "lightsail", now())
	req.Header.Set("User-Agent", "paasout")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("Lightsail API: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Type       string `json:"__type"`
			Code       string `json:"code"`
			Message    string `json:"message"`
			MessageCap string `json:"Message"`
		}
		_ = json.Unmarshal(data, &e)
		typ := e.Type
		if typ == "" {
			typ = resp.Header.Get("X-Amzn-ErrorType")
		}
		if i := strings.LastIndex(typ, "#"); i >= 0 {
			typ = typ[i+1:]
		}
		if i := strings.Index(typ, ":"); i >= 0 {
			typ = typ[:i]
		}
		msg := e.Message
		if msg == "" {
			msg = e.MessageCap
		}
		return &APIError{Status: resp.StatusCode, Type: typ, Message: msg}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Bundle is a Lightsail bundle (an instance size and price).
type Bundle struct {
	BundleID               string   `json:"bundleId"`
	Name                   string   `json:"name"`
	Price                  float64  `json:"price"` // USD per month
	CPUCount               int      `json:"cpuCount"`
	DiskSizeInGb           int      `json:"diskSizeInGb"`
	RAMSizeInGb            float64  `json:"ramSizeInGb"`
	IsActive               bool     `json:"isActive"`
	SupportedPlatforms     []string `json:"supportedPlatforms"`
	SupportedAppCategories []string `json:"supportedAppCategories"`
	PublicIpv4AddressCount *int     `json:"publicIpv4AddressCount"`
}

// Bundles lists active bundles.
func (c *Client) Bundles(ctx context.Context, region string) ([]Bundle, error) {
	var all []Bundle
	token := ""
	for i := 0; i < 50; i++ {
		var out struct {
			Bundles       []Bundle `json:"bundles"`
			NextPageToken string   `json:"nextPageToken"`
		}
		in := map[string]any{"includeInactive": false}
		if token != "" {
			in["pageToken"] = token
		}
		if err := c.call(ctx, region, "GetBundles", in, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Bundles...)
		if out.NextPageToken == "" {
			return all, nil
		}
		token = out.NextPageToken
	}
	return all, nil
}

// KeyPair is a Lightsail key pair.
type KeyPair struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// KeyPairs lists the region's key pairs.
func (c *Client) KeyPairs(ctx context.Context, region string) ([]KeyPair, error) {
	var all []KeyPair
	token := ""
	for i := 0; i < 50; i++ {
		var out struct {
			KeyPairs      []KeyPair `json:"keyPairs"`
			NextPageToken string    `json:"nextPageToken"`
		}
		in := map[string]any{}
		if token != "" {
			in["pageToken"] = token
		}
		if err := c.call(ctx, region, "GetKeyPairs", in, &out); err != nil {
			return nil, err
		}
		all = append(all, out.KeyPairs...)
		if out.NextPageToken == "" {
			break
		}
		token = out.NextPageToken
	}
	return all, nil
}

// ImportKeyPair imports an OpenSSH public key line under name.
func (c *Client) ImportKeyPair(ctx context.Context, region, name, pub string) error {
	return c.call(ctx, region, "ImportKeyPair", map[string]string{"keyPairName": name, "publicKeyBase64": pub}, nil)
}

// Tag is a resource tag.
type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

// Instance is the part of a Lightsail instance PaaSOut uses.
type Instance struct {
	Name            string `json:"name"`
	BundleID        string `json:"bundleId"`
	PublicIPAddress string `json:"publicIpAddress"`
	State           struct {
		Code int    `json:"code"`
		Name string `json:"name"` // pending, running, ...
	} `json:"state"`
	Location struct {
		AvailabilityZone string `json:"availabilityZone"`
		RegionName       string `json:"regionName"`
	} `json:"location"`
	Hardware struct {
		RAMSizeInGb float64 `json:"ramSizeInGb"`
	} `json:"hardware"`
	Tags []Tag `json:"tags"`
}

// Tagged reports whether the instance carries tag key k.
func (in Instance) Tagged(k string) bool {
	for _, t := range in.Tags {
		if t.Key == k {
			return true
		}
	}
	return false
}

// Instances lists the region's instances.
func (c *Client) Instances(ctx context.Context, region string) ([]Instance, error) {
	var all []Instance
	token := ""
	for i := 0; i < 50; i++ {
		var out struct {
			Instances     []Instance `json:"instances"`
			NextPageToken string     `json:"nextPageToken"`
		}
		in := map[string]any{}
		if token != "" {
			in["pageToken"] = token
		}
		if err := c.call(ctx, region, "GetInstances", in, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Instances...)
		if out.NextPageToken == "" {
			break
		}
		token = out.NextPageToken
	}
	return all, nil
}

// Instance gets one instance by name.
func (c *Client) Instance(ctx context.Context, region, name string) (*Instance, error) {
	var out struct {
		Instance Instance `json:"instance"`
	}
	if err := c.call(ctx, region, "GetInstance", map[string]string{"instanceName": name}, &out); err != nil {
		return nil, err
	}
	return &out.Instance, nil
}

// CreateRequest is an instance to create.
type CreateRequest struct {
	InstanceNames    []string `json:"instanceNames"`
	AvailabilityZone string   `json:"availabilityZone"`
	BlueprintID      string   `json:"blueprintId"`
	BundleID         string   `json:"bundleId"`
	KeyPairName      string   `json:"keyPairName,omitempty"`
	UserData         string   `json:"userData"`
	Tags             []Tag    `json:"tags"`
}

// CreateInstance creates one instance. Lightsail answers with operations, not the instance.
func (c *Client) CreateInstance(ctx context.Context, region string, r CreateRequest) error {
	var out struct {
		Operations []struct {
			Status       string `json:"status"`
			ErrorCode    string `json:"errorCode"`
			ErrorDetails string `json:"errorDetails"`
		} `json:"operations"`
	}
	if err := c.call(ctx, region, "CreateInstances", r, &out); err != nil {
		return err
	}
	for _, op := range out.Operations {
		if op.Status == "Failed" {
			return fmt.Errorf("Lightsail couldn't create the instance: %s %s", op.ErrorCode, op.ErrorDetails)
		}
	}
	return nil
}

// PortInfo is a public port rule.
type PortInfo struct {
	FromPort  int      `json:"fromPort"`
	ToPort    int      `json:"toPort"`
	Protocol  string   `json:"protocol"`
	Cidrs     []string `json:"cidrs"`
	IPv6Cidrs []string `json:"ipv6Cidrs"`
}

// OpenPort opens a public port on an instance (adding to, not replacing, its rules).
func (c *Client) OpenPort(ctx context.Context, region, name string, p PortInfo) error {
	return c.call(ctx, region, "OpenInstancePublicPorts", map[string]any{"instanceName": name, "portInfo": p}, nil)
}
