package signals_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// tableFrame returns a frame that holds table entries and nothing else: subjects numbered from firstSubject, each
// with a plugin id of textLen bytes, and sources numbered from 1, each naming the subject numbered subjectOf. The
// tables take entries that Validate has accepted, so these frames are not validated.
func tableFrame(firstSubject uint32, subjects, textLen, sources int, subjectOf uint32) *signals.Frame {
	var f signals.Frame
	for i := range subjects {
		f.Meta.Subjects = append(f.Meta.Subjects, signals.SubjectEntry{
			N: firstSubject + uint32(i), PluginID: strings.Repeat("p", textLen),
		})
	}
	for i := range sources {
		f.Meta.Sources = append(f.Meta.Sources, signals.SourceEntry{
			N: 1 + uint32(i), ID: "s", Subject: subjectOf,
		})
	}
	return &f
}

func TestSessionTablesHoldWhatWasAdded(t *testing.T) {
	var tables signals.SessionTables
	require.False(t, tables.HasSubject(1))
	require.False(t, tables.HasSource(1))
	require.NoError(t, tables.Add(tableFrame(1, 2, 10, 3, 1)))
	for _, n := range []uint32{1, 2} {
		require.True(t, tables.HasSubject(n))
	}
	for _, n := range []uint32{1, 2, 3} {
		require.True(t, tables.HasSource(n))
	}
	require.False(t, tables.HasSubject(3))
	require.False(t, tables.HasSource(4))
	subjects, sources := tables.Entries()
	require.Equal(t, 2, subjects)
	require.Equal(t, 3, sources)
	frame := tableFrame(1, 2, 10, 3, 1)
	require.Equal(t, frame.Size(), tables.Bytes(), "the bytes are the ones that the size of a frame's tables counts")
}

// addEntries adds a frame of count subjects that weigh the same, numbered from first, and returns the next number.
func addEntries(t testing.TB, tables *signals.SessionTables, first uint32, count, textLen int) (uint32, error) {
	t.Helper()
	return first + uint32(count), tables.Add(tableFrame(first, count, textLen, 0, 0))
}

// fillEntries fills a session's subject table to MaxSessionTableEntries with small entries, and then adds extra more.
func fillEntries(t testing.TB, extra int) error {
	t.Helper()
	var tables signals.SessionTables
	next := uint32(1)
	for range signals.MaxSessionTableEntries / signals.MaxTableEntries {
		var err error
		next, err = addEntries(t, &tables, next, signals.MaxTableEntries, 1)
		require.NoError(t, err)
	}
	if extra == 0 {
		return nil
	}
	_, err := addEntries(t, &tables, next, extra, 1)
	return err
}

// fillBytes fills a session's tables to MaxSessionTableBytes exactly, with entries of 4096 bytes, and then adds extra
// entries of one byte of text.
func fillBytes(t testing.TB, extra int) error {
	t.Helper()
	const entry = 4096
	var tables signals.SessionTables
	next := uint32(1)
	for range signals.MaxSessionTableBytes / entry / signals.MaxTableEntries {
		var err error
		next, err = addEntries(t, &tables, next, signals.MaxTableEntries, entry-4)
		require.NoError(t, err)
	}
	require.Equal(t, signals.MaxSessionTableBytes, tables.Bytes())
	if extra == 0 {
		return nil
	}
	_, err := addEntries(t, &tables, next, extra, 1)
	return err
}

func TestTheTablesAreBoundedByEntries(t *testing.T) {
	var tables signals.SessionTables
	next := uint32(1)
	for range signals.MaxSessionTableEntries / signals.MaxTableEntries {
		var err error
		next, err = addEntries(t, &tables, next, signals.MaxTableEntries, 1)
		require.NoError(t, err)
	}
	before, _ := tables.Entries()
	require.Equal(t, signals.MaxSessionTableEntries, before)
	_, err := addEntries(t, &tables, next, 1, 1)
	requireRule(t, err, signals.RuleTableSize)
	after, _ := tables.Entries()
	require.Equal(t, before, after, "a frame that does not fit adds nothing")
	require.False(t, tables.HasSubject(next))
}

func TestTheTablesAreBoundedByBytes(t *testing.T) {
	// An entry of 4096 bytes: the number and a plugin id of 4092. Four thousand and ninety-six of them are the cap.
	const entry = 4096
	count := signals.MaxSessionTableBytes / entry
	var tables signals.SessionTables
	next := uint32(1)
	for range count / signals.MaxTableEntries {
		var err error
		next, err = addEntries(t, &tables, next, signals.MaxTableEntries, entry-4)
		require.NoError(t, err)
	}
	require.Equal(t, signals.MaxSessionTableBytes, tables.Bytes())
	_, err := addEntries(t, &tables, next, 1, 1)
	requireRule(t, err, signals.RuleTableSize)
	require.Equal(t, signals.MaxSessionTableBytes, tables.Bytes(), "a frame that does not fit adds nothing")
}

func TestRetiringFreesTheBytesAndTheNumbers(t *testing.T) {
	var tables signals.SessionTables
	require.NoError(t, tables.Add(tableFrame(1, 3, 100, 2, 3)))
	full := tables.Bytes()
	require.NoError(t, tables.Retire(signals.Retirement{Sources: []uint32{1}, Subjects: []uint32{1, 2}}))
	require.False(t, tables.HasSource(1))
	require.True(t, tables.HasSource(2))
	require.False(t, tables.HasSubject(1))
	require.False(t, tables.HasSubject(2))
	require.True(t, tables.HasSubject(3))
	require.Less(t, tables.Bytes(), full)
	subjects, sources := tables.Entries()
	require.Equal(t, 1, subjects)
	require.Equal(t, 1, sources)
	require.NoError(t, tables.Retire(signals.Retirement{Sources: []uint32{2}, Subjects: []uint32{3}}))
	require.Zero(t, tables.Bytes())
}

func TestARetirementOfANumberTheSessionDoesNotHoldIsRefused(t *testing.T) {
	for name, retirement := range map[string]struct {
		rule signals.Rule
		r    signals.Retirement
	}{
		"a subject that was never sent":       {signals.RuleSubjectRef, signals.Retirement{Subjects: []uint32{9}}},
		"a source that was never sent":        {signals.RuleSourceRef, signals.Retirement{Sources: []uint32{9}}},
		"a source that is listed twice":       {signals.RuleSourceRef, signals.Retirement{Sources: []uint32{1, 1}}},
		"a subject that is listed twice":      {signals.RuleSubjectRef, signals.Retirement{Subjects: []uint32{2, 2}}},
		"one held number and one that is not": {signals.RuleSourceRef, signals.Retirement{Sources: []uint32{1, 9}}},
	} {
		t.Run(name, func(t *testing.T) {
			var tables signals.SessionTables
			require.NoError(t, tables.Add(tableFrame(1, 2, 10, 2, 2)))
			bytes := tables.Bytes()
			requireRule(t, tables.Retire(retirement.r), retirement.rule)
			require.Equal(t, bytes, tables.Bytes(), "a refused retirement retires nothing")
			require.True(t, tables.HasSource(1))
		})
	}
	var tables signals.SessionTables
	require.NoError(t, tables.Add(tableFrame(1, 1, 10, 1, 1)))
	require.NoError(t, tables.Retire(signals.Retirement{Sources: []uint32{1}}))
	requireRule(t, tables.Retire(signals.Retirement{Sources: []uint32{1}}), signals.RuleSourceRef)
}

// A subject goes with or after every held source that names it, so that no held source points at a subject that is
// gone.
func TestASubjectIsRetiredWithOrAfterTheSourcesThatNameIt(t *testing.T) {
	setup := func(t *testing.T) *signals.SessionTables {
		var tables signals.SessionTables
		require.NoError(t, tables.Add(tableFrame(1, 2, 10, 2, 1)))
		return &tables
	}
	t.Run("before its source", func(t *testing.T) {
		tables := setup(t)
		requireRule(t, tables.Retire(signals.Retirement{Subjects: []uint32{1}}), signals.RuleSourceEntry)
		require.True(t, tables.HasSubject(1), "a refused retirement retires nothing")
		// One of its two sources is left.
		requireRule(t, tables.Retire(signals.Retirement{Subjects: []uint32{1}, Sources: []uint32{1}}),
			signals.RuleSourceEntry)
	})
	t.Run("with all its sources", func(t *testing.T) {
		tables := setup(t)
		require.NoError(t, tables.Retire(signals.Retirement{Subjects: []uint32{1}, Sources: []uint32{1, 2}}))
		require.False(t, tables.HasSubject(1))
	})
	t.Run("after its sources", func(t *testing.T) {
		tables := setup(t)
		require.NoError(t, tables.Retire(signals.Retirement{Sources: []uint32{1, 2}}))
		require.NoError(t, tables.Retire(signals.Retirement{Subjects: []uint32{1}}))
	})
	t.Run("a subject that no source names, by itself", func(t *testing.T) {
		tables := setup(t)
		require.NoError(t, tables.Retire(signals.Retirement{Subjects: []uint32{2}}))
		require.True(t, tables.HasSubject(1))
	})
}
