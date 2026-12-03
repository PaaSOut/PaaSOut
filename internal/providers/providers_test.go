package providers

import (
	"strings"
	"testing"
)

func TestMissingTokenMessage(t *testing.T) {
	one := (&MissingTokenError{Info: Info{Title: "X", TokenEnv: []string{"A", "B"}}}).Error()
	both := (&MissingTokenError{Info: Info{Title: "Y", TokenEnv: []string{"A", "B"}, TokenAllRequired: true}}).Error()
	if !strings.Contains(one, "A or B") || !strings.Contains(both, "A and B") {
		t.Errorf("%q / %q", one, both)
	}
}

func TestAreaOf(t *testing.T) {
	for region, want := range map[string]Area{"nyc": USEast, "nyc1": USEast, "fra": EUCentral, "fsn1": EUCentral, "oregon": USWest,
		"lon": EUWest, "ams3": EUWest, "sgp1": AsiaSE, "syd": Australia, "blr": India, "tor1": Canada, "eu": EUWest, "us": USEast, "": Unknown} {
		if got := AreaOf(region); got != want {
			t.Errorf("%s: %q, want %q", region, got, want)
		}
	}
}

func TestPickSize(t *testing.T) {
	sizes := []Size{
		{Slug: "big", MemoryMB: 8192, PriceMonthly: 48, Shared: true},
		{Slug: "fit", MemoryMB: 4096, PriceMonthly: 24, Shared: true},
		{Slug: "arm", MemoryMB: 4096, PriceMonthly: 10, Shared: true, Arch: "arm64"},
		{Slug: "dedicated", MemoryMB: 4096, PriceMonthly: 20},
		{Slug: "elsewhere", MemoryMB: 4096, PriceMonthly: 5, Shared: true, Regions: []string{"other"}},
	}
	if s, ok := PickSize(sizes, "here", 3584); !ok || s.Slug != "fit" {
		t.Errorf("picked %+v", s)
	}
}

func TestCloudInitSecurity(t *testing.T) {
	on, off := CloudInit(true), CloudInit(false)
	for _, want := range []string{"packages: [git, curl, openssl, ufw, unattended-upgrades]", `APT::Periodic::Unattended-Upgrade \"1\"`,
		`Unattended-Upgrade::Automatic-Reboot \"false\"`, "PasswordAuthentication no", "PermitRootLogin prohibit-password", "ufw --force enable"} {
		if !strings.Contains(on, want) {
			t.Errorf("cloud-init lacks %q", want)
		}
	}
	for _, unwanted := range []string{"unattended-upgrades", "PasswordAuthentication", "sshd_config"} {
		if strings.Contains(off, unwanted) {
			t.Errorf("--skip security-updates still has %q", unwanted)
		}
	}
	if !strings.Contains(off, "get.docker.com") || !strings.Contains(off, "ufw --force enable") {
		t.Error("the rest of the setup must not depend on security-updates")
	}
}
