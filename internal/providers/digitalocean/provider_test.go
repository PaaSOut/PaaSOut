package digitalocean

import (
	"testing"

	"github.com/paasout/paasout/internal/adaptertest"
)

func TestContract(t *testing.T) { adaptertest.Provider(t, Provider{}) }
