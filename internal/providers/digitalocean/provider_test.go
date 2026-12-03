package digitalocean

import (
	"testing"

	"github.com/hillelcoren/paasout/internal/adaptertest"
)

func TestContract(t *testing.T) { adaptertest.Provider(t, Provider{}) }
