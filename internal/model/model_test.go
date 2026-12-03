package model

import "testing"

func TestVolumeNamesDontCollideAcrossApps(t *testing.T) {
	if a, b := VolumeName("blog", "main-data"), VolumeName("blog-main", "data"); a == b {
		t.Fatalf("blog/main-data and blog-main/data share %q", a)
	}
}
