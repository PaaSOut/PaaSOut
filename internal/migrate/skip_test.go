package migrate

import "testing"

func TestSkipNames(t *testing.T) {
	Features["acme-feature"] = "a test feature"
	defer delete(Features, "acme-feature")
	got, err := SkipNames([]string{"acme-feature", " acme-feature,"})
	if err != nil || len(got) != 1 || got[0] != "acme-feature" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := SkipNames([]string{"nope"}); err == nil {
		t.Fatal("an unknown feature must be refused")
	}
	if !(Inputs{Skip: got}).Skipped("acme-feature") || (Inputs{}).Skipped("acme-feature") {
		t.Fatal("Skipped")
	}
}
