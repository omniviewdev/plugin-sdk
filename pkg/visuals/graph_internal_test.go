package visuals

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A pack decodes its graph member as part of the whole document, where a second graph member can follow the first.
func TestAPackDeclaresItsGraphOnce(t *testing.T) {
	var document struct {
		Graph GraphSection `json:"graph"`
	}
	require.EqualError(t, strictDecode([]byte(`{"graph":{},"graph":{}}`), &document), "graph is declared twice")
}
