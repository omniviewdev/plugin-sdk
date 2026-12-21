package signals

// SessionTables is the tables that one session holds: the numbers of the subject entries and of the log source entries
// that it has sent and not retired, and what they weigh. A sink keeps one. It implements Tables, so that a stream frame
// is checked against it, and it holds in one place, for every sink, the two bounds of a session's tables
// (MaxSessionTableEntries and MaxSessionTableBytes) and the rules of a retirement. A sink calls Frame.Validate with the
// tables, then Add, to send a frame, and Retire to send a SessionRetired report.
//
// It frees the numbering of the session and nothing else: a number that is retired is never used again, and what the
// host keeps of an entry for the rows that it has taken is the host's. It is not safe for use by more than one
// goroutine: a session has one sender.
type SessionTables struct {
	subjects map[uint32]int
	sources  map[uint32]heldSource
	bytes    int
}

// heldSource is what a session keeps of a source entry: its weight and the number of the subject that it names.
type heldSource struct {
	size    int
	subject uint32
}

// HasSubject reports whether the session holds the subject numbered n.
func (t *SessionTables) HasSubject(n uint32) bool {
	_, held := t.subjects[n]
	return held
}

// HasSource reports whether the session holds the log source numbered n.
func (t *SessionTables) HasSource(n uint32) bool {
	_, held := t.sources[n]
	return held
}

// Entries returns how many entries the session holds of the subject table, and then of the log source table.
func (t *SessionTables) Entries() (int, int) { return len(t.subjects), len(t.sources) }

// Bytes returns the bytes that the held entries weigh, as the size of a frame's tables counts them.
func (t *SessionTables) Bytes() int { return t.bytes }

// Add adds the entries of a stream frame, which the caller has checked against the tables with Frame.Validate, so that
// their numbers are new and follow each other. It refuses with an *Error of the rule RuleTableSize, and adds nothing,
// a frame that would take a table past MaxSessionTableEntries or the tables past MaxSessionTableBytes: the session
// retires entries first.
func (t *SessionTables) Add(f *Frame) error {
	size := 0
	for i := range f.Meta.Subjects {
		size += subjectEntrySize(&f.Meta.Subjects[i])
	}
	for i := range f.Meta.Sources {
		size += sourceEntrySize(&f.Meta.Sources[i])
	}
	if len(t.subjects)+len(f.Meta.Subjects) > MaxSessionTableEntries ||
		len(t.sources)+len(f.Meta.Sources) > MaxSessionTableEntries {
		return refuseFrame(RuleTableSize, "the frame would take a table of the session past the entries that it holds")
	}
	if t.bytes+size > MaxSessionTableBytes {
		return refuseFrame(RuleTableSize, "the frame would take the tables of the session past the bytes that they hold")
	}
	if t.subjects == nil {
		t.subjects = make(map[uint32]int, len(f.Meta.Subjects))
		t.sources = make(map[uint32]heldSource, len(f.Meta.Sources))
	}
	for i := range f.Meta.Subjects {
		e := &f.Meta.Subjects[i]
		t.subjects[e.N] = subjectEntrySize(e)
	}
	for i := range f.Meta.Sources {
		e := &f.Meta.Sources[i]
		t.sources[e.N] = heldSource{size: sourceEntrySize(e), subject: e.Subject}
	}
	t.bytes += size
	return nil
}

// Retire drops the entries that the retirement names, and frees their bytes. A retirement is refused whole, and drops
// nothing, when it breaks one of two rules: it names a number that the session does not hold, which a number that it
// names twice is the second time (RuleSubjectRef and RuleSourceRef), or it would leave a held source that names a
// retired subject (RuleSourceEntry). A subject is retired with or after every source that names it.
func (t *SessionTables) Retire(r Retirement) error {
	subjects, err := retiredNumbers(r.Subjects, RuleSubjectRef, "a subject", t.HasSubject)
	if err != nil {
		return err
	}
	sources, err := retiredNumbers(r.Sources, RuleSourceRef, "a source", t.HasSource)
	if err != nil {
		return err
	}
	if len(subjects) > 0 {
		for n, held := range t.sources {
			_, going := sources[n]
			if _, gone := subjects[held.subject]; gone && !going {
				return refuseFrame(RuleSourceEntry,
					"the retirement leaves a source of the session that names a subject that it retires")
			}
		}
	}
	for n := range subjects {
		t.bytes -= t.subjects[n]
		delete(t.subjects, n)
	}
	for n := range sources {
		t.bytes -= t.sources[n].size
		delete(t.sources, n)
	}
	return nil
}

// retiredNumbers returns the set of the numbers, and refuses one that is not held or is listed twice.
func retiredNumbers(numbers []uint32, rule Rule, what string, held func(uint32) bool) (map[uint32]struct{}, *Error) {
	if len(numbers) == 0 {
		return nil, nil
	}
	set := make(map[uint32]struct{}, len(numbers))
	for _, n := range numbers {
		if _, again := set[n]; again || !held(n) {
			return nil, refuseFrame(rule, "the retirement names "+what+" that the session does not hold, or names it twice")
		}
		set[n] = struct{}{}
	}
	return set, nil
}
