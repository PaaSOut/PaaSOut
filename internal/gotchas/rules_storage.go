package gotchas

import (
	"sort"
	"strings"
)

func init() {
	register(Rule{ID: "object-storage", Title: "File storage stays where it is", Check: checkObjectStorage})
}

// Env key prefixes, suffixes and names that mean object storage. Only names are reported.
var (
	storagePrefixes = []string{"SPACES_", "DO_SPACES_", "AWS_BUCKET", "AWS_S3_", "S3_", "R2_", "CLOUDFLARE_R2_", "BUCKETEER_", "CLOUDCUBE_"}
	storageSuffixes = []string{"_BUCKET", "_BUCKET_NAME"}
	storageNames    = map[string]bool{"BUCKET": true, "BUCKET_NAME": true}
)

// storageHosts are hostnames whose presence in a non-secret value means object storage.
var storageHosts = []struct{ host, name string }{
	{"digitaloceanspaces.com", "Spaces"}, {"r2.cloudflarestorage.com", "R2"}, {".r2.dev", "R2"},
	{"s3.amazonaws.com", "S3"}, {".s3.", "S3"}, {"//s3.", "S3"}, {"//s3-", "S3"},
}

// checkObjectStorage notes file storage (DigitalOcean Spaces, S3, Cloudflare R2) the app reaches
// through its own variables. It isn't part of the app: it stays where it is, CDN included, and
// the app keeps using it with the same credentials. Secret values are never read.
func checkObjectStorage(in Input) []Finding {
	keys, kinds := map[string]bool{}, map[string]bool{}
	for _, e := range in.App.AllEnv() {
		k := strings.ToUpper(e.Key)
		hit := storageNames[k]
		for _, p := range storagePrefixes {
			hit = hit || strings.HasPrefix(k, p)
		}
		for _, s := range storageSuffixes {
			hit = hit || strings.HasSuffix(k, s)
		}
		v := strings.ToLower(e.Value)
		if e.Secret {
			v = "" // never look at a secret
		}
		if (k == "FILESYSTEM_DISK" || k == "FILESYSTEM_DRIVER" || k == "FILESYSTEM_CLOUD") && (v == "s3" || v == "spaces" || v == "r2") {
			hit = true
		}
		for _, h := range storageHosts {
			if strings.Contains(v, h.host) && (h.name != "S3" || strings.Contains(v, "amazonaws.com")) {
				hit = true
				kinds[h.name] = true
			}
		}
		if !hit {
			continue
		}
		keys[e.Key] = true
		switch {
		case strings.HasPrefix(k, "SPACES_") || strings.HasPrefix(k, "DO_SPACES_"):
			kinds["Spaces"] = true
		case strings.HasPrefix(k, "R2_") || strings.HasPrefix(k, "CLOUDFLARE_R2_"):
			kinds["R2"] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	if len(kinds) == 0 {
		kinds["S3"] = true
	}
	var names []string
	for _, n := range []string{"Spaces", "S3", "R2"} {
		if kinds[n] {
			names = append(names, n)
		}
	}
	var list []string
	for k := range keys {
		list = append(list, k)
	}
	sort.Strings(list)
	return []Finding{{Severity: Info, Handled: true,
		Detail: "File storage stays where it is (" + strings.Join(names, ", ") + "), with its CDN; the app keeps the same credentials. PaaSOut doesn't copy or move it. Found through " + strings.Join(list, ", ") + ".",
		Fix:    "Nothing to move. If browsers upload straight to the bucket, add the preview URL to its CORS origins to test before cutover.",
	}}
}
