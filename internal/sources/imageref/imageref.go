// Package imageref parses container image references ("ghcr.io/acme/web:1.2@sha256:...") into
// the model, for sources that read images from a compose file or a PaaS API.
package imageref

import (
	"strings"

	"github.com/hillelcoren/paasout/internal/model"
)

// Parse splits an image reference into registry, repository, tag and digest. The registry is
// the first path component when it looks like a host (has a dot or port, or is localhost).
func Parse(ref string) model.ImageRef {
	var out model.ImageRef
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "@"); i >= 0 {
		ref, out.Digest = ref[:i], ref[i+1:]
	}
	if i := strings.LastIndex(ref, ":"); i >= 0 && !strings.Contains(ref[i:], "/") {
		ref, out.Tag = ref[:i], ref[i+1:]
	}
	if first, rest, ok := strings.Cut(ref, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		out.Registry, ref = first, rest
	}
	out.Repository = ref
	return out
}

// Base is the last path component of a repository ("bitnami/postgresql" -> "postgresql").
func Base(repository string) string {
	if i := strings.LastIndex(repository, "/"); i >= 0 {
		return repository[i+1:]
	}
	return repository
}
