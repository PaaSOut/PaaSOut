package selfhosted

import "testing"

// Coolify and Dokploy fill ${paasout:db:<name>:url} from the database they created: it gets
// sslmode=disable too (see bindings.LocalDBURL).
func TestDBURLFieldDisablesSSLForPostgres(t *testing.T) {
	d := DBInfo{URL: "postgres://app:pw@z0ynitmgjj6ac3q74m4lloht:5432/app"}
	if got, _ := d.Field("url"); got != "postgres://app:pw@z0ynitmgjj6ac3q74m4lloht:5432/app?sslmode=disable" {
		t.Errorf("%q", got)
	}
}
