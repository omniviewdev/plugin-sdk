package logsv2

import "time"

const (
	// BreakerThreshold is how many permanent failures of one class in a row hold promotions back.
	BreakerThreshold = 3
	// StartBurst is how many sources a session opens at once.
	StartBurst = 10
	// StartInterval is the time between the openings of a session after its burst: ten each second.
	StartInterval = 100 * time.Millisecond
)

// startBucket limits the openings of a session.
type startBucket struct{}

func newStartBucket() startBucket { return startBucket{} }

// reader is the goroutine that opens and reads one source.
type reader struct{}

// reconcile brings the slots in line with the selection and the limit.
func (s *scheduler) reconcile() {}

// release stops whatever a source that is no longer selected, or has left the catalog, holds.
func (s *scheduler) release(e *entry) { s.leaveQueues(e) }

func (s *scheduler) slotDeadline() (time.Time, bool) { return time.Time{}, false }

func (s *scheduler) onSlotTimer(time.Time) {}

func (s *scheduler) handleIn(any) {}
