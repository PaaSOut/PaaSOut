package secrets

import "testing"

func TestParseEnv(t *testing.T) {
	m, err := ParseEnv("# c\nA=1\nexport B=\"two words\"\nC='x\ny'\nD=plain # note\nE=\"a\\nb\"\nF=\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "B": "two words", "C": "x\ny", "D": "plain", "E": "a\nb", "F": ""}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %q, want %q", k, m[k], v)
		}
	}
	m, err = ParseEnv("APP_KEY=\"base64:abc\" # laravel\nDB_PASSWORD='p#w' # db\nNEXT=1\n")
	if err != nil || m["APP_KEY"] != "base64:abc" || m["DB_PASSWORD"] != "p#w" || m["NEXT"] != "1" {
		t.Errorf("comments after quoted values: %v %q", err, m)
	}
	if _, err := ParseEnv("A=\"x\" junk\n"); err == nil {
		t.Error("text after a closing quote must be an error")
	}
	if _, err := ParseEnv("NOEQUALS\n"); err == nil {
		t.Error("expected error")
	}
	if _, err := ParseEnv("A='open\n"); err == nil {
		t.Error("expected unterminated error")
	}
}

func TestFormatRoundTrip(t *testing.T) {
	in := map[string]string{"PEM": "-----BEGIN-----\nabc\n-----END-----", "P": "s3cr$t \"q\""}
	s, err := FormatEnvFile(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ParseEnv(s)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range in {
		if out[k] != v {
			t.Errorf("%s: %q", k, out[k])
		}
	}
	if _, err := FormatEnvFile(map[string]string{"X": "it's"}); err == nil {
		t.Error("single quote must be refused")
	}
}

func TestRedactor(t *testing.T) {
	r := &Redactor{}
	r.Add("supersecretvalue", "abc")
	if got := r.Redact("token=supersecretvalue abc"); got != "token=[redacted] abc" {
		t.Errorf("got %q", got)
	}
}
