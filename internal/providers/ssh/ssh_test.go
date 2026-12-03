package ssh

import "testing"

func TestSecurityFindings(t *testing.T) {
	rules := func(f *Facts) (out []string) {
		for _, g := range SecurityFindings(f) {
			out = append(out, string(g.Severity)+":"+g.Rule)
		}
		return out
	}
	if got := rules(ParseProbe("OS=Ubuntu\nAUTOUPDATES=0\nSSHPASSWORD=yes\n")); len(got) != 2 || got[0] != "info:security-updates-off" || got[1] != "warning:ssh-password-login" {
		t.Errorf("insecure server: %v", got)
	}
	if got := rules(ParseProbe("AUTOUPDATES=1\nSSHPASSWORD=no\n")); len(got) != 0 {
		t.Errorf("secure server: %v", got)
	}
	// No apt, or sshd -T unreadable: unknown, so nothing is claimed.
	if f := ParseProbe("SSHPASSWORD=\n"); f.AutoSecurityUpdates != nil || f.PasswordSSH != nil || len(SecurityFindings(f)) != 0 {
		t.Errorf("unknown: %+v", f)
	}
}
