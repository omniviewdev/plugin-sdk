package user

import (
	"context"
	"time"

	"metrics/inst"
)

func load(ctx context.Context, d time.Duration) {
	inst.LoadDuration.Record(ctx, d.Seconds()) // want `unit-conversion: value recorded into "omniview.binding.duration" \(unit "ms"\) is a duration in "s"`
}
