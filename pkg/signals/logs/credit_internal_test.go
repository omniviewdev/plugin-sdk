package logs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A source holds a share of the session's credit, and gets back what its lines held: a batch says how much of its
// credit is each source's.
func TestABatchKeepsTheCreditOfEachSource(t *testing.T) {
	var b Batcher
	b.Add(lineOf(1, 3), 10, nil, epoch)
	b.Add(lineOf(2, 3), 5, nil, epoch)
	b.Add(lineOf(1, 3), 7, nil, epoch)
	b.Add(lineOf(3, 3), 0, nil, epoch) // a line that the SDK wrote holds none
	batch, ok := b.Take()
	require.True(t, ok)
	require.EqualValues(t, 22, batch.Credit)
	require.Equal(t, []SourceCredit{{Source: 1, Credit: 17}, {Source: 2, Credit: 5}}, batch.Credits)
	_, again := b.Take()
	require.False(t, again)
	b.Add(lineOf(4, 3), 4, nil, epoch)
	next, _ := b.Take()
	require.Equal(t, []SourceCredit{{Source: 4, Credit: 4}}, next.Credits, "a batch starts with no credit of the last")
}
