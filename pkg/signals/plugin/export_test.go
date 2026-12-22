package signalsplugin

// MaxStreamSessions is the most sessions that a client holds at once, and MaxLateAnswers the most answers of ended
// sessions that a stream waits for.
const (
	MaxStreamSessions = maxStreamSessions
	MaxLateAnswers    = maxLateAnswers
)

// HeldSinks returns how many goroutines of the client are in a call of a sink's.
func HeldSinks(c *Client) int {
	c.life.Lock()
	defer c.life.Unlock()
	return c.sinking
}

// SetStreamHook makes f run when c.Open has its stream and before it opens the session on it. It is set before c opens
// anything.
func SetStreamHook(c *Client, f func()) { c.hookStream = f }

// SetIssuedHook makes f run when a session of c has its number and before its open is sent. It is set before c opens
// anything.
func SetIssuedHook(c *Client, f func(id uint64)) { c.hookIssued = f }

// HeldSessions returns how many sessions hold a place of the client.
func HeldSessions(c *Client) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.held)
}
