package flight

// Clock and Timer let the external tests drive a StallDetector with a fake clock.
type (
	Clock = clock
	Timer = timer
)

// SetClock makes d use c instead of the real clock.
func SetClock(d *StallDetector, c Clock) { d.clock = c }
