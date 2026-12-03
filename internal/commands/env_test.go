package commands

import "testing"

func TestStripANSI(t *testing.T) {
	if got := StripANSI("\x1b[1m\x1b[31m !     \x1b[0m\x1b[0mfailed\r"); got != " !     failed" {
		t.Errorf("%q", got)
	}
}
