package selfhosted

import (
	"context"
	"fmt"

	"github.com/hillelcoren/paasout/internal/runtimes"
)

// LoadRecord reads the deploy record Deploy left in the app's directory on the server into
// d.Bundle, for a step that gets no bundle (paasout remove): it names the app's project,
// applications and databases in the platform.
func LoadRecord(ctx context.Context, d *runtimes.Deployment, file string) error {
	path := d.Bundle.Dir + "/" + file
	content, err := ReadSecretFile(ctx, d.Server, path)
	if err != nil {
		return err
	}
	if content == "" {
		return fmt.Errorf("%s isn't on the server, so PaaSOut can't tell which of the platform's resources are the app's", path)
	}
	b := *d.Bundle
	b.Files = append(append([]runtimes.File(nil), b.Files...), runtimes.File{Path: file, Content: []byte(content), Mode: 0o644})
	d.Bundle = &b
	return nil
}
