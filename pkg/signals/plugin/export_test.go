package signalsplugin

// MaxStreamSessions is the most sessions that a client holds at once.
const MaxStreamSessions = maxStreamSessions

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
