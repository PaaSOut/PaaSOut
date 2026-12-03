package gotchas

import (
	"strings"
	"testing"

	"github.com/hillelcoren/paasout/internal/model"
)

func storageFinding(app *model.App) *Finding {
	for _, f := range Check(Input{App: app, Runtime: "compose"}) {
		if f.Rule == "object-storage" {
			return &f
		}
	}
	return nil
}

func TestObjectStorage(t *testing.T) {
	f := storageFinding(fixture(t, "acme-parts.yaml"))
	if f == nil || f.Severity != Info || !f.Handled {
		t.Fatalf("Spaces not reported as handled: %+v", f)
	}
	for _, want := range []string{"stays where it is (Spaces)", "with its CDN", "same credentials", "doesn't copy or move it", "SPACES_KEY", "ASSET_URL"} {
		if !strings.Contains(f.Detail, want) {
			t.Errorf("detail lacks %q: %s", want, f.Detail)
		}
	}
	// Names only: no value from the spec reaches the finding.
	for _, value := range []string{"acme-uploads", "nyc3", "cdn.digitaloceanspaces"} {
		if strings.Contains(f.Detail+f.Fix, value) {
			t.Errorf("finding shows a value (%s): %s", value, f.Detail)
		}
	}
	// No file storage: nothing to say.
	if f := storageFinding(fixture(t, "laravel-multi.yaml")); f != nil {
		t.Errorf("fired on laravel-multi: %+v", f)
	}
}

// A database kept with --keep is still a managed one the server connects to, without the
// suggestion to move it.
func TestKeptManagedDatabase(t *testing.T) {
	app := fixture(t, "acme-parts.yaml")
	app.Databases[1].Kept = true
	for _, f := range Check(Input{App: app, Runtime: "compose"}) {
		if f.Rule != "managed-database" {
			continue
		}
		kept := strings.Contains(f.Detail, `"reports"`)
		if kept != strings.Contains(f.Detail, "(--keep)") || (kept && strings.Contains(f.Fix, "--databases move")) {
			t.Errorf("%+v", f)
		}
	}
}

func TestObjectStorageVariants(t *testing.T) {
	app := func(env ...model.EnvVar) *model.App {
		return &model.App{Name: "acme", Source: model.Origin{Kind: "heroku"}, Env: env,
			Components: []model.Component{{Name: "web", Kind: model.KindService}}}
	}
	cases := []struct {
		name string
		env  []model.EnvVar
		want string // "" = must not fire
	}{
		{"r2 endpoint", []model.EnvVar{{Key: "AWS_ENDPOINT", Value: "https://abc.r2.cloudflarestorage.com"}, {Key: "AWS_SECRET_ACCESS_KEY", Secret: true}}, "(R2)"},
		{"laravel s3 disk", []model.EnvVar{{Key: "FILESYSTEM_DISK", Value: "s3"}}, "(S3)"},
		{"bucket suffix", []model.EnvVar{{Key: "UPLOADS_BUCKET", Value: "acme-files"}}, "(S3)"},
		{"aws s3 url", []model.EnvVar{{Key: "AWS_URL", Value: "https://acme-files.s3.us-east-1.amazonaws.com"}}, "(S3)"},
		{"r2 keys", []model.EnvVar{{Key: "R2_ACCESS_KEY_ID", Secret: true}}, "(R2)"},
		// AWS credentials alone (e.g. for email) aren't file storage.
		{"ses only", []model.EnvVar{{Key: "AWS_ACCESS_KEY_ID", Secret: true}, {Key: "AWS_DEFAULT_REGION", Value: "us-east-1"}, {Key: "MAIL_MAILER", Value: "ses"}}, ""},
		// A local disk isn't object storage.
		{"local disk", []model.EnvVar{{Key: "FILESYSTEM_DISK", Value: "local"}}, ""},
		// A secret's value is never looked at, even when it would match.
		{"secret endpoint", []model.EnvVar{{Key: "STORAGE_ENDPOINT", Secret: true, Value: "https://nyc3.digitaloceanspaces.com"}}, ""},
	}
	for _, c := range cases {
		f := storageFinding(app(c.env...))
		switch {
		case c.want == "" && f != nil:
			t.Errorf("%s: fired: %s", c.name, f.Detail)
		case c.want != "" && (f == nil || !strings.Contains(f.Detail, c.want)):
			t.Errorf("%s: %+v", c.name, f)
		}
	}
}
