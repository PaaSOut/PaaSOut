package lightsail

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hillelcoren/paasout/internal/adaptertest"
	"github.com/hillelcoren/paasout/internal/providers"
)

func TestContract(t *testing.T) { adaptertest.Provider(t, Provider{}) }

const (
	// rsaKey's key pair is on the fake account; its fingerprint is EC2-style (MD5 of the DER
	// public key, from `ssh-keygen -e -m pkcs8 | openssl pkey -pubin -outform der | openssl md5 -c`).
	rsaKey   = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQDq6veuyg/jEQmr7lUadH/3SETJSo2dzkRCXzFaOpfwTGO3chJ2a4BmGvg1jhP1/NET5vAocBibn4ZbpxQUPNCUBnmbKA7W+VykA6O+7OuF/4kFDnGQrAvDFAo4r70YLDIATHBlE72i/g4k78nKVwgM2H34OeB6rD+0mNBdvjSHclpPVYU37pOgsZNJvbcES5YeUBiFYOPdGSiKMdikGt1VcbDE+nAU5Ay9QWZyNXloeSioSfN9pX3ruOO5lZWGksm1M6Ei4Z55CcVH2PzsHOakwekio5lm19n6BaL+bFVb0VO42n7PnNtlgGOGjgbotmkVfcsn8kYXj1kcM6vNcSfz a@laptop"
	rsaFP    = "d2:72:82:55:3b:43:48:c8:c7:14:48:ec:ba:02:6b:40"
	newRSA   = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQCqHM85xyVf0yXxDjU22O/5ctgZCUohJ3KmRjN2Y4qhvk44RJTRVX0sKpdKz44WDyznMUCU8hzxlHiFrmZ9QpbcBM6mPsop+TAyviXBT2rmV+y6S8bgiZuAKQPHg07BZ/MUgzAISKk+Z72qk3C4sThHTCT/ATP4PY1VjpXs+aO9qi+bImsVzdDa+KzqUjxhZ0/r40z2b+M199l7PnkqzUdYLelDwdac2gib8xiXI/ERWZbO9sykkl21SrO9+8VWoLcLCWTU4QhjTLsqOCx6v1ps1EC7pliedarvKsxCEtdjSrKu/b+PrWv/O11kKtld5m3fzcbfbX5DjkCPO11gkTK9 b@laptop"
	edKey    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl me@laptop"
	testID   = "AKIDEXAMPLE"
	testSecr = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
)

// TestSign checks the signer against the AWS SigV4 test suite's post-header-key-sort case
// (github.com/awslabs/aws-c-auth tests/aws-signing-test-suite/v4/post-header-key-sort).
func TestSign(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://example.amazonaws.com/", nil)
	req.Header.Set("My-Header1", "value1")
	sign(req, nil, Credentials{AccessKeyID: testID, SecretAccessKey: testSecr}, "us-east-1", "service", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;my-header1;x-amz-date, Signature=c5410059b04c1ee005303aed430f6e6645f61f4dc9e1461ec8f8916fdf18852c"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("signature\n got %s\nwant %s", got, want)
	}
	req2, _ := http.NewRequest("POST", "https://example.amazonaws.com/", nil)
	sign(req2, nil, Credentials{AccessKeyID: testID, SecretAccessKey: testSecr, SessionToken: "tok"}, "us-east-1", "service", time.Now())
	if req2.Header.Get("X-Amz-Security-Token") != "tok" || !strings.Contains(req2.Header.Get("Authorization"), "x-amz-security-token") {
		t.Error("session token not sent or not signed")
	}
}

func TestLaunchScript(t *testing.T) {
	s, err := launchScript(providers.CloudInit(true), "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#!/bin/bash\n", "apt-get -o DPkg::Lock::Timeout=300 update -y\n", "install -y git curl openssl ufw unattended-upgrades\n",
		`APT::Periodic::Unattended-Upgrade "1";\n`, "PermitRootLogin prohibit-password", "if sshd -t; then",
		`sh -c 'curl -fsSL https://get.docker.com | sh'`, `sh -c 'ufw allow OpenSSH && ufw allow 80/tcp && ufw allow 443/tcp && ufw allow 443/udp && ufw --force enable'`,
		`echo '\''/swapfile none swap sw 0 0'\'' >> /etc/fstab`, "docker network create paasout)'\n", "/home/ubuntu/.ssh/authorized_keys"} {
		if !strings.Contains(s, want) {
			t.Errorf("launch script lacks %q:\n%s", want, s)
		}
	}
	if strings.Index(s, "authorized_keys") > strings.Index(s, "apt-get") {
		t.Error("the SSH key should be installed before the slow setup")
	}
	if _, err := launchScript("#cloud-config\nwrite_files: []\n", ""); err == nil {
		t.Error("unsupported cloud-config accepted")
	}
}

type call struct {
	region, op string
	body       map[string]any
}

type fake struct {
	mu    sync.Mutex
	calls []call
	gets  int
}

func (f *fake) ops(op string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.op == op {
			out = append(out, c)
		}
	}
	return out
}

var scopeRe = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/(\d{8})/([a-z0-9-]+)/lightsail/aws4_request, SignedHeaders=([a-z0-9;-]+), Signature=[0-9a-f]{64}$`)

func instance(name, state, ip string, tagged bool) map[string]any {
	tags := []any{}
	if tagged {
		tags = append(tags, map[string]any{"key": "paasout"})
	}
	return map[string]any{"name": name, "bundleId": "medium_3_0", "blueprintId": "ubuntu_24_04", "publicIpAddress": ip, "username": "ubuntu",
		"state": map[string]any{"code": 16, "name": state}, "location": map[string]any{"availabilityZone": "eu-west-2a", "regionName": "eu-west-2"},
		"hardware": map[string]any{"cpuCount": 2, "ramSizeInGb": 4.0}, "tags": tags}
}

func awsError(w http.ResponseWriter, typ, msg string) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	w.WriteHeader(400)
	json.NewEncoder(w).Encode(map[string]any{"__type": typ, "message": msg, "code": typ})
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m := scopeRe.FindStringSubmatch(r.Header.Get("Authorization"))
		if r.Method != "POST" || r.URL.Path != "/" || r.Header.Get("Content-Type") != "application/x-amz-json-1.1" || m == nil {
			t.Errorf("bad request %s %s %q %q", r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Authorization"))
			awsError(w, "InvalidSignatureException", "bad request")
			return
		}
		// Re-sign what was received with the signed headers only: the signature must match.
		check, _ := http.NewRequest("POST", "http://"+r.Host+"/", nil)
		for _, h := range strings.Split(m[3], ";") {
			if h != "host" && h != "x-amz-date" {
				check.Header.Set(h, r.Header.Get(h))
			}
		}
		when, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		sign(check, body, Credentials{AccessKeyID: testID, SecretAccessKey: testSecr}, m[2], "lightsail", when)
		if check.Header.Get("Authorization") != r.Header.Get("Authorization") {
			awsError(w, "InvalidSignatureException", "The request signature we calculated does not match the signature you provided.")
			return
		}
		region := m[2]
		op := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "Lightsail_20161128.")
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		f.mu.Lock()
		f.calls = append(f.calls, call{region, op, in})
		f.mu.Unlock()
		out := map[string]any{}
		switch op {
		case "GetBundles":
			bundle := func(id string, price, ram float64, cpu, disk int, ipv4 int, platform string, active bool) map[string]any {
				return map[string]any{"bundleId": id, "name": id, "price": price, "ramSizeInGb": ram, "cpuCount": cpu, "diskSizeInGb": disk,
					"isActive": active, "supportedPlatforms": []string{platform}, "publicIpv4AddressCount": ipv4, "power": 1000, "transferPerMonthInGb": 4096}
			}
			if in["pageToken"] == "page2" {
				out["bundles"] = []any{
					bundle("medium_ipv6_3_0", 19.5, 4, 2, 80, 0, "LINUX_UNIX", true),
					bundle("medium_win_3_0", 40, 4, 2, 80, 1, "WINDOWS", true),
					bundle("medium_2_0", 20, 4, 2, 80, 1, "LINUX_UNIX", false),
					bundle("large_3_0", 44, 8, 2, 160, 1, "LINUX_UNIX", true),
				}
				break
			}
			out["bundles"] = []any{
				bundle("nano_3_0", 5, 0.5, 2, 20, 1, "LINUX_UNIX", true),
				bundle("small_3_0", 12, 2, 2, 60, 1, "LINUX_UNIX", true),
				bundle("medium_3_0", 24, 4, 2, 80, 1, "LINUX_UNIX", true),
			}
			out["nextPageToken"] = "page2"
		case "GetKeyPairs":
			out["keyPairs"] = []any{}
			if region == "us-east-1" {
				out["keyPairs"] = []any{map[string]any{"name": "laptop-rsa", "fingerprint": rsaFP, "arn": "arn:aws:lightsail:us-east-1:111122223333:KeyPair/fake"}}
			}
		case "ImportKeyPair":
			out["operation"] = map[string]any{"status": "Succeeded", "operationType": "ImportKeyPair"}
		case "GetInstances":
			switch region {
			case "us-east-1":
				out["instances"] = []any{instance("apps-1", "running", "203.0.113.7", false)}
			case "us-east-2":
				awsError(w, "AccessDeniedException", "not allowed in this region")
				return
			case "eu-west-2":
				out["instances"] = []any{instance("apps-1", "running", "203.0.113.8", true), instance("apps-2", "running", "203.0.113.9", true)}
			case "ap-northeast-2": // not a region PaaSOut picks by default
				out["instances"] = []any{instance("apps-7", "running", "203.0.113.10", true)}
			default:
				out["instances"] = []any{}
			}
		case "CreateInstances":
			out["operations"] = []any{map[string]any{"status": "Started", "operationType": "CreateInstance", "resourceName": "apps-3"}}
		case "GetInstance":
			f.mu.Lock()
			f.gets++
			n := f.gets
			f.mu.Unlock()
			switch n {
			case 1:
				awsError(w, "NotFoundException", "The Instance does not exist.")
				return
			case 2:
				out["instance"] = instance("apps-3", "pending", "", true)
			default:
				out["instance"] = instance("apps-3", "running", "192.0.2.42", true)
			}
		case "OpenInstancePublicPorts":
			out["operation"] = map[string]any{"status": "Succeeded"}
		default:
			t.Errorf("unexpected operation %s", op)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(s.Close)
	return f, s
}

func testClient(t *testing.T) (*fake, providers.Client) {
	f, s := newFake(t)
	t.Setenv("AWS_ACCESS_KEY_ID", testID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", testSecr)
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	c, err := Provider{BaseURL: s.URL}.Client()
	if err != nil {
		t.Fatal(err)
	}
	c.(*client).every = time.Millisecond
	return f, c
}

func TestMissingSecret(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", testID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	if _, err := (Provider{}).Client(); err == nil {
		t.Error("an access key id without its secret must not make a client")
	}
}

func TestSizes(t *testing.T) {
	f, c := testClient(t)
	sizes, err := c.Sizes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, s := range sizes {
		slugs = append(slugs, s.Slug)
	}
	if strings.Join(slugs, ",") != "nano_3_0,small_3_0,medium_3_0,large_3_0" {
		t.Errorf("want active Linux bundles with an IPv4 over both pages, got %v", slugs)
	}
	s, ok := providers.PickSize(sizes, "us-east-1a", 3584)
	if !ok || s.Slug != "medium_3_0" || s.MemoryMB != 4096 || s.PriceMonthly != 24 || !s.Shared || s.DiskGB != 80 || s.Currency != "" {
		t.Errorf("pick %+v", s)
	}
	if calls := f.ops("GetBundles"); len(calls) != 2 || calls[0].region != "us-east-1" || calls[0].body["includeInactive"] != false {
		t.Errorf("GetBundles calls %+v", calls)
	}
}

func TestBadCredentials(t *testing.T) {
	_, s := newFake(t)
	t.Setenv("AWS_ACCESS_KEY_ID", testID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "wrong-secret")
	c, _ := Provider{BaseURL: s.URL}.Client()
	_, err := c.Sizes(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refused the credentials") || strings.Contains(err.Error(), "wrong-secret") {
		t.Errorf("%v", err)
	}
}

func TestEnsureSSHKey(t *testing.T) {
	f, c := testClient(t)
	id, err := c.EnsureSSHKey(context.Background(), "paasout-laptop", rsaKey)
	if err != nil || id != "laptop-rsa" || len(f.ops("ImportKeyPair")) != 0 {
		t.Errorf("existing RSA key pair: %q %v", id, err)
	}
	id, err = c.EnsureSSHKey(context.Background(), "paasout-laptop", newRSA)
	imports := f.ops("ImportKeyPair")
	if err != nil || !strings.HasPrefix(id, "paasout-laptop-") || len(imports) != 1 || imports[0].body["keyPairName"] != id ||
		imports[0].body["publicKeyBase64"] != strings.TrimSuffix(newRSA, " b@laptop") || imports[0].region != "us-east-1" {
		t.Errorf("new RSA key: %q %v %+v", id, err, imports)
	}
	// Lightsail imports only RSA keys: an ed25519 key is left to the launch script.
	before := len(f.ops("GetKeyPairs"))
	id, err = c.EnsureSSHKey(context.Background(), "paasout-laptop", edKey)
	if err != nil || !strings.HasPrefix(id, "paasout-laptop-") || len(f.ops("GetKeyPairs")) != before || len(f.ops("ImportKeyPair")) != 1 {
		t.Errorf("ed25519 key: %q %v", id, err)
	}
}

func TestFindServer(t *testing.T) {
	f, c := testClient(t)
	s, err := c.FindServer(context.Background(), "apps-1", "")
	if err != nil || s == nil || s.ID != "eu-west-2/apps-1" || s.PublicIP != "203.0.113.8" || s.Region != "eu-west-2a" {
		t.Errorf("want the tagged apps-1 in eu-west-2 (skipping the untagged one and the denied region): %+v %v", s, err)
	}
	if calls := f.ops("GetInstances"); calls[0].region != "us-east-1" {
		t.Errorf("the home region is searched first: %+v", calls[0])
	}
	if s, err := c.FindServer(context.Background(), "apps-9", ""); s != nil || err != nil {
		t.Errorf("apps-9: %+v %v", s, err)
	}
}

// An apply interrupted after creating an instance in a region the person chose (not one of
// PaaSOut's defaults) must find it on the retry, or the retry fails on the duplicate name.
func TestFindServerInPlannedRegion(t *testing.T) {
	_, c := testClient(t)
	s, err := c.FindServer(context.Background(), "apps-7", "ap-northeast-2a")
	if err != nil || s == nil || s.ID != "ap-northeast-2/apps-7" {
		t.Errorf("want apps-7 in the planned region ap-northeast-2: %+v %v", s, err)
	}
}

func TestCreateAndWait(t *testing.T) {
	f, c := testClient(t)
	key, _ := c.EnsureSSHKey(context.Background(), "paasout-laptop", newRSA)
	s, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-3", Region: "eu-west-2a", Size: "medium_3_0",
		SSHKeyID: key, UserData: providers.CloudInit(true), Tags: []string{"paasout"}})
	if err != nil || s.ID != "eu-west-2/apps-3" {
		t.Fatalf("%+v %v", s, err)
	}
	// The key pair is regional: it's imported into eu-west-2 too.
	if imports := f.ops("ImportKeyPair"); len(imports) != 2 || imports[1].region != "eu-west-2" {
		t.Errorf("imports %+v", imports)
	}
	creates := f.ops("CreateInstances")
	if len(creates) != 1 {
		t.Fatalf("creates %+v", creates)
	}
	b := creates[0].body
	ud, _ := b["userData"].(string)
	names, _ := b["instanceNames"].([]any)
	tags, _ := b["tags"].([]any)
	if creates[0].region != "eu-west-2" || b["availabilityZone"] != "eu-west-2a" || b["blueprintId"] != "ubuntu_24_04" || b["bundleId"] != "medium_3_0" ||
		b["keyPairName"] != key || len(names) != 1 || names[0] != "apps-3" || len(tags) != 1 || tags[0].(map[string]any)["key"] != "paasout" ||
		!strings.HasPrefix(ud, "#!/bin/bash") || !strings.Contains(ud, "get.docker.com") {
		t.Errorf("create body %v", b)
	}
	ready, err := c.WaitReady(context.Background(), s.ID)
	if err != nil || ready.PublicIP != "192.0.2.42" || ready.Status != "running" || f.gets != 3 {
		t.Fatalf("%+v %v gets=%d", ready, err, f.gets)
	}
	ports := f.ops("OpenInstancePublicPorts")
	var got []string
	for _, p := range ports {
		pi := p.body["portInfo"].(map[string]any)
		cidrs, _ := json.Marshal(pi["cidrs"])
		got = append(got, p.region+" "+p.body["instanceName"].(string)+" "+pi["protocol"].(string)+string(cidrs))
		if pi["fromPort"] != pi["toPort"] {
			t.Errorf("port range %v", pi)
		}
	}
	if strings.Join(got, ",") != `eu-west-2 apps-3 tcp["0.0.0.0/0"],eu-west-2 apps-3 tcp["0.0.0.0/0"],eu-west-2 apps-3 udp["0.0.0.0/0"]` {
		t.Errorf("open ports %v", got)
	}

	// An ed25519 key goes in through the launch script, with Lightsail's default key pair.
	ed, _ := c.EnsureSSHKey(context.Background(), "paasout-laptop", edKey)
	if _, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "apps-4", Region: "us-east-1", Size: "medium_3_0",
		SSHKeyID: ed, UserData: providers.CloudInit(true)}); err != nil {
		t.Fatal(err)
	}
	b = f.ops("CreateInstances")[1].body
	if _, set := b["keyPairName"]; set || !bytes.Contains([]byte(b["userData"].(string)), []byte("AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl")) ||
		b["availabilityZone"] != "us-east-1a" {
		t.Errorf("ed25519 create body %v", b)
	}
	if _, err := c.CreateServer(context.Background(), providers.CreateRequest{Name: "x", Region: "us-east-1a", VPC: "vpc-1"}); err == nil {
		t.Error("a VPC was accepted")
	}
}
