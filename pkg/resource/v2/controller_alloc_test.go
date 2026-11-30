//go:build !race

package resourcev2 //nolint:testpackage // Count the constructor's own allocations.

import "testing"

// newControllerAllocations is what the constructor allocated before the
// credential seam existed. Installing the seam must not add to it.
const newControllerAllocations = 12

// The race detector instruments allocation (its count differs by platform), so
// this assertion exists only in builds without it.
func TestNewControllerAllocationsAreUnchangedByTheCredentialSeam(t *testing.T) {
	cfg := controllerConfig()
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := NewController(cfg); err != nil {
			panic(err)
		}
	})
	if allocs > newControllerAllocations {
		t.Fatalf("NewController allocated %v objects, want at most %d", allocs, newControllerAllocations)
	}
}
