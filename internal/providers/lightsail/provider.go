package lightsail

import (
	"context"
	"crypto/md5"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/hillelcoren/paasout/internal/providers"
)

func init() { providers.Register(Provider{}) }

// Provider is Amazon Lightsail instances.
type Provider struct {
	// BaseURL overrides the API endpoint for every region (tests).
	BaseURL string
}

var info = providers.Info{
	Name: "lightsail", Title: "Amazon Lightsail",
	TokenAllRequired: true,
	TokenEnv:         []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
	TokenHelp: "Create an access key for an IAM user at https://console.aws.amazon.com/iam/home#/users (Security credentials > Create access key) whose policy allows lightsail:GetBundles, lightsail:GetKeyPairs, lightsail:ImportKeyPair, " +
		"lightsail:GetInstances, lightsail:GetInstance, lightsail:CreateInstances, lightsail:TagResource and lightsail:OpenInstancePublicPorts, then export AWS_ACCESS_KEY_ID=... and AWS_SECRET_ACCESS_KEY=... " +
		"(plus AWS_SESSION_TOKEN for temporary credentials; AWS_REGION sets the home region, default us-east-1).",
	SSHUser:  "ubuntu",
	SizeHelp: "https://aws.amazon.com/lightsail/pricing/",
}

func (Provider) Info() providers.Info { return info }

func (p Provider) Client() (providers.Client, error) {
	id, secret := providers.Token("AWS_ACCESS_KEY_ID"), providers.Token("AWS_SECRET_ACCESS_KEY")
	if id == "" || secret == "" {
		return nil, &providers.MissingTokenError{Info: info}
	}
	home := providers.Token("AWS_REGION", "AWS_DEFAULT_REGION")
	if home == "" {
		home = "us-east-1"
	}
	return &client{c: &Client{Creds: Credentials{AccessKeyID: id, SecretAccessKey: secret, SessionToken: providers.Token("AWS_SESSION_TOKEN")}, BaseURL: p.BaseURL},
		home: home, every: 5 * time.Second, keys: map[string]sshKey{}}, nil
}

// regions are Lightsail availability zones (a region plus a zone letter): Virginia, Ohio,
// Oregon, Canada, London, Frankfurt, Stockholm, Mumbai, Singapore, Tokyo, Sydney.
var regions = map[providers.Area]string{
	providers.USEast: "us-east-1a", providers.USCentral: "us-east-2a", providers.USWest: "us-west-2a", providers.Canada: "ca-central-1a",
	providers.EUWest: "eu-west-2a", providers.EUCentral: "eu-central-1a", providers.EUNorth: "eu-north-1a",
	providers.India: "ap-south-1a", providers.AsiaSE: "ap-southeast-1a", providers.AsiaNE: "ap-northeast-1a", providers.Australia: "ap-southeast-2a",
	providers.Unknown: "us-east-1a",
}

func (Provider) RegionFor(area providers.Area) string { return providers.Nearest(area, regions) }

// regionOf turns an availability zone (us-east-1a) or a region (us-east-1) into the region.
func regionOf(zone string) string {
	if n := len(zone); n > 0 && zone[n-1] >= 'a' && zone[n-1] <= 'z' {
		return zone[:n-1]
	}
	return zone
}

// zoneOf turns a region into its first availability zone; a zone stays as it is.
func zoneOf(r string) string {
	if regionOf(r) == r {
		return r + "a"
	}
	return r
}

// sshKey is what EnsureSSHKey learned about a key, for CreateServer in another region.
type sshKey struct {
	pub      string // "type base64"
	imported bool   // an ssh-rsa key imported as a key pair (Lightsail imports nothing else)
}

type client struct {
	c     *Client
	home  string
	every time.Duration
	mu    sync.Mutex
	keys  map[string]sshKey // by key pair name
}

// Sizes lists Linux bundles with a public IPv4. Lightsail bundles are all burstable
// (shared-CPU) x86 instances, billed monthly in USD at the same price in every region.
func (c *client) Sizes(ctx context.Context) ([]providers.Size, error) {
	bundles, err := c.c.Bundles(ctx, c.home)
	if err != nil {
		return nil, err
	}
	var out []providers.Size
	for _, b := range bundles {
		linux := false
		for _, p := range b.SupportedPlatforms {
			linux = linux || p == "LINUX_UNIX"
		}
		ipv4 := b.PublicIpv4AddressCount == nil || *b.PublicIpv4AddressCount > 0
		if !b.IsActive || !linux || !ipv4 || strings.Contains(b.BundleID, "ipv6") || len(b.SupportedAppCategories) > 0 {
			continue
		}
		out = append(out, providers.Size{Slug: b.BundleID, MemoryMB: int(math.Round(b.RAMSizeInGb * 1024)), VCPUs: b.CPUCount, DiskGB: b.DiskSizeInGb,
			PriceMonthly: b.Price, Shared: true, Arch: "x86_64"})
	}
	return out, nil
}

// keyPairName is the name PaaSOut imports a key under: the given name plus a hash of the key,
// so a key pair with that name is always this key.
func keyPairName(name string, blob []byte) string {
	sum := sha256.Sum256(blob)
	var b strings.Builder
	for _, r := range name {
		if r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-_") + "-" + fmt.Sprintf("%x", sum[:4])
}

// fingerprints are the forms a key pair's fingerprint may take for this key: MD5 of the
// OpenSSH key blob, and (as EC2 does for imported keys) MD5 of the DER public key.
func fingerprints(keyType string, blob []byte) []string {
	colon := func(b []byte) string {
		parts := make([]string, len(b))
		for i, x := range b {
			parts[i] = fmt.Sprintf("%02x", x)
		}
		return strings.Join(parts, ":")
	}
	s := md5.Sum(blob)
	out := []string{colon(s[:])}
	if keyType == "ssh-rsa" {
		if pk, err := parseRSA(blob); err == nil {
			if der, err := x509.MarshalPKIXPublicKey(pk); err == nil {
				d := md5.Sum(der)
				out = append(out, colon(d[:]))
			}
		}
	}
	return out
}

// parseRSA reads an ssh-rsa key blob: string "ssh-rsa", mpint e, mpint n.
func parseRSA(blob []byte) (*rsa.PublicKey, error) {
	var parts [][]byte
	for len(blob) > 0 {
		if len(blob) < 4 {
			return nil, errors.New("short key")
		}
		n := binary.BigEndian.Uint32(blob)
		if uint32(len(blob)-4) < n {
			return nil, errors.New("short key")
		}
		parts = append(parts, blob[4:4+n])
		blob = blob[4+n:]
	}
	if len(parts) != 3 || string(parts[0]) != "ssh-rsa" {
		return nil, errors.New("not an RSA key")
	}
	e := new(big.Int).SetBytes(parts[1])
	if !e.IsInt64() || e.Int64() > math.MaxInt32 {
		return nil, errors.New("bad RSA exponent")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(parts[2]), E: int(e.Int64())}, nil
}

// EnsureSSHKey makes sure an ssh-rsa key is a key pair in the home region (found by
// fingerprint or by PaaSOut's name for it, imported otherwise). Lightsail imports only RSA
// keys; other keys (ed25519, ecdsa) are installed by the launch script instead. Either way the
// id is the key pair name.
func (c *client) EnsureSSHKey(ctx context.Context, name, pub string) (string, error) {
	f := strings.Fields(pub)
	if len(f) < 2 {
		return "", fmt.Errorf("not an SSH public key")
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return "", fmt.Errorf("not an SSH public key: %w", err)
	}
	kp := keyPairName(name, blob)
	k := sshKey{pub: f[0] + " " + f[1], imported: f[0] == "ssh-rsa"}
	if k.imported {
		if kp, err = c.ensureKeyPair(ctx, c.home, kp, k.pub, fingerprints(f[0], blob)); err != nil {
			return "", err
		}
	}
	c.mu.Lock()
	c.keys[kp] = k
	c.mu.Unlock()
	return kp, nil
}

// ensureKeyPair returns the name of the region's key pair for pub, importing it as name if
// it isn't there.
func (c *client) ensureKeyPair(ctx context.Context, region, name, pub string, fps []string) (string, error) {
	pairs, err := c.c.KeyPairs(ctx, region)
	if err != nil {
		return "", err
	}
	for _, p := range pairs {
		if p.Name == name {
			return name, nil
		}
		for _, fp := range fps {
			if strings.EqualFold(p.Fingerprint, fp) {
				return p.Name, nil
			}
		}
	}
	return name, c.c.ImportKeyPair(ctx, region, name, pub)
}

// searchRegions is where FindServer looks: the planned region (where the server would be
// created) if given, the home region, then every region PaaSOut picks by default.
func (c *client) searchRegions(planned string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range []string{regionOf(planned), c.home} {
		if r != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, a := range []providers.Area{providers.USEast, providers.USCentral, providers.USWest, providers.Canada, providers.EUWest,
		providers.EUCentral, providers.EUNorth, providers.India, providers.AsiaSE, providers.AsiaNE, providers.Australia} {
		if r := regionOf(regions[a]); !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// FindServer looks for a PaaSOut-tagged instance by name in the planned region, the home
// region and the regions PaaSOut creates in by default. Default regions the credentials may
// not use are skipped.
func (c *client) FindServer(ctx context.Context, name, planned string) (*providers.Server, error) {
	for i, region := range c.searchRegions(planned) {
		list, err := c.c.Instances(ctx, region)
		var apiErr *APIError
		if err != nil && i > 0 && errors.As(err, &apiErr) && (apiErr.Type == "AccessDeniedException" || apiErr.Type == "UnrecognizedClientException") {
			continue
		}
		if err != nil {
			return nil, err
		}
		for j := range list {
			if list[j].Name == name && list[j].Tagged("paasout") {
				return server(&list[j], region), nil
			}
		}
	}
	return nil, nil
}

func (c *client) CreateServer(ctx context.Context, r providers.CreateRequest) (*providers.Server, error) {
	zone := zoneOf(r.Region)
	region := regionOf(zone)
	if r.VPC != "" {
		return nil, fmt.Errorf("Lightsail instances can't join a VPC at creation; leave out --vpc")
	}
	c.mu.Lock()
	k, known := c.keys[r.SSHKeyID]
	c.mu.Unlock()
	keyPair := ""
	if known && k.imported {
		keyPair = r.SSHKeyID
		if region != c.home {
			f := strings.Fields(k.pub)
			blob, _ := base64.StdEncoding.DecodeString(f[1])
			name, err := c.ensureKeyPair(ctx, region, r.SSHKeyID, k.pub, fingerprints(f[0], blob))
			if err != nil {
				return nil, err
			}
			keyPair = name
		}
	} else if !known && r.SSHKeyID != "" {
		keyPair = r.SSHKeyID // a key pair named by the caller
	}
	script, err := launchScript(r.UserData, k.pub)
	if err != nil {
		return nil, err
	}
	tags := []Tag{{Key: "paasout"}}
	for _, t := range r.Tags {
		if t != "paasout" {
			tags = append(tags, Tag{Key: t})
		}
	}
	if err := c.c.CreateInstance(ctx, region, CreateRequest{InstanceNames: []string{r.Name}, AvailabilityZone: zone, BlueprintID: "ubuntu_24_04",
		BundleID: r.Size, KeyPairName: keyPair, UserData: script, Tags: tags}); err != nil {
		return nil, err
	}
	return &providers.Server{ID: region + "/" + r.Name, Name: r.Name, Status: "pending", Region: zone, Size: r.Size}, nil
}

// webPorts are opened on Lightsail's own firewall, which allows only 22 and 80 by default.
var webPorts = []PortInfo{
	{FromPort: 80, ToPort: 80, Protocol: "tcp"},
	{FromPort: 443, ToPort: 443, Protocol: "tcp"},
	{FromPort: 443, ToPort: 443, Protocol: "udp"}, // HTTP/3
}

// WaitReady polls until the instance is running with a public IPv4, then opens ports 80 and
// 443 to everyone (idempotent, so a reused instance gets them too).
func (c *client) WaitReady(ctx context.Context, id string) (*providers.Server, error) {
	region, name, ok := strings.Cut(id, "/")
	if !ok || region == "" || name == "" {
		return nil, fmt.Errorf("bad Lightsail server id %q (want region/name)", id)
	}
	for {
		in, err := c.c.Instance(ctx, region, name)
		var apiErr *APIError
		if err != nil && !(errors.As(err, &apiErr) && apiErr.Type == "NotFoundException") {
			return nil, err // just created: GetInstance may briefly not find it
		}
		if err == nil && in.State.Name == "running" && in.PublicIPAddress != "" {
			for _, p := range webPorts {
				p.Cidrs, p.IPv6Cidrs = []string{"0.0.0.0/0"}, []string{"::/0"}
				if err := c.c.OpenPort(ctx, region, name, p); err != nil {
					return nil, fmt.Errorf("opening port %d/%s: %w", p.FromPort, p.Protocol, err)
				}
			}
			return server(in, region), nil
		}
		state := "not found yet"
		if in != nil {
			state = in.State.Name
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("Lightsail instance %s not running in time (%s)", name, state)
		case <-time.After(c.every):
		}
	}
}

func server(in *Instance, region string) *providers.Server {
	return &providers.Server{ID: region + "/" + in.Name, Name: in.Name, Status: in.State.Name, PublicIP: in.PublicIPAddress,
		Region: in.Location.AvailabilityZone, Size: in.BundleID, MemoryMB: int(math.Round(in.Hardware.RAMSizeInGb * 1024))}
}
