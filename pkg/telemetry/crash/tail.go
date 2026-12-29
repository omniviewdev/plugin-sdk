package crash

// StderrTailBytes is how much of the process's stderr the crash monitor keeps
// (Options.TeeStderr) and Collect reads back.
const StderrTailBytes = 64 << 10

// tailRing keeps the last cap bytes written to it. It is not safe for
// concurrent use.
type tailRing struct {
	buf  []byte
	pos  int // next write index
	full bool
}

func newTailRing(n int) *tailRing { return &tailRing{buf: make([]byte, n)} }

// Write stores p, dropping the oldest bytes beyond the capacity.
func (r *tailRing) Write(p []byte) (int, error) {
	n := len(p)
	size := len(r.buf)
	if n >= size {
		copy(r.buf, p[n-size:])
		r.pos, r.full = 0, true
		return n, nil
	}
	c := copy(r.buf[r.pos:], p)
	if c < n {
		copy(r.buf, p[c:])
		r.full = true
	}
	r.pos = (r.pos + n) % size
	if r.pos == 0 {
		r.full = true
	}
	return n, nil
}

// Bytes returns a copy of the retained bytes, oldest first.
func (r *tailRing) Bytes() []byte {
	if !r.full {
		return append([]byte(nil), r.buf[:r.pos]...)
	}
	out := make([]byte, 0, len(r.buf))
	out = append(out, r.buf[r.pos:]...)
	return append(out, r.buf[:r.pos]...)
}
