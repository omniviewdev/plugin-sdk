package instanceclock_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/instanceclock"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

func TestOverrideIsPrivateToOneTransport(t *testing.T) {
	mounted, ordinary := &credential.Plugin{}, &credential.Plugin{}
	clock := timeutil.NewFakeClock()
	instanceclock.Set(mounted, clock)
	if instanceclock.Get(mounted) != clock {
		t.Fatal("mounted transport did not receive its clock")
	}
	if _, ok := instanceclock.Get(ordinary).(timeutil.RealClock); !ok {
		t.Fatal("an unconfigured transport lost the production clock")
	}
}
