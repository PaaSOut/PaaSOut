package selfhosted

import (
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// ImageVersion is the version of a database image ("postgres:16-alpine", "mysql:8.4.3",
// "postgres:17.2" or a bare tag "17.2") that picks the client image a data copy runs: the major
// for Postgres ("16"), major.minor for MySQL ("8.4"). It is "" when the tag says nothing usable
// (latest, a digest), and the copy then uses its default client.
func ImageVersion(engine model.Engine, image string) string {
	image, _, _ = strings.Cut(image, "@")
	tag := image
	if i := strings.LastIndex(image, ":"); i >= 0 {
		tag = image[i+1:]
	}
	if strings.Contains(tag, "/") {
		return "" // a registry port, not a tag
	}
	end := 0
	dots := 0
	for end < len(tag) {
		c := tag[end]
		if c == '.' && engine == model.EngineMySQL && dots == 0 && end > 0 {
			dots++
		} else if c < '0' || c > '9' {
			break
		}
		end++
	}
	return strings.TrimSuffix(tag[:end], ".")
}
