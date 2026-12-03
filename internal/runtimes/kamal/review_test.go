package kamal

import "testing"

func TestImageVersionShortDigest(t *testing.T) {
	if got := imageVersion("", "sha256:abc"); got != "abc" {
		t.Errorf("%q", got)
	}
	if got := imageVersion("", "sha256:0123456789abcdef0123"); got != "0123456789ab" {
		t.Errorf("%q", got)
	}
	if got := imageVersion("1.2", ""); got != "1.2" {
		t.Errorf("%q", got)
	}
}
