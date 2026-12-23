package contract_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// What is written is what the reader takes: a description that ParseDescribe refuses is not written.
func TestADescriptionTheReaderRefusesIsNotWritten(t *testing.T) {
	good := contract.Describe{Format: contract.DescribeFormat, ID: "acme", Capabilities: []string{"resource"}}
	_, err := contract.MarshalDescribe(good)
	require.NoError(t, err)
	for name, change := range map[string]func(*contract.Describe){
		"a capability that is no name": func(d *contract.Describe) { d.Capabilities = []string{"custom/name"} },
		"a capability twice":           func(d *contract.Describe) { d.Capabilities = []string{"resource", "resource"} },
		"an id that is not fit":        func(d *contract.Describe) { d.ID = "Not Fit" },
		"another format":               func(d *contract.Describe) { d.Format = "other" },
	} {
		described := good
		change(&described)
		_, err = contract.MarshalDescribe(described)
		require.Error(t, err, name)
	}
}
