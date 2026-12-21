package signals

import (
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// checkTables checks the entries of the frame's tables, and the numbers that they are given.
func (v *validator) checkTables(session known) *Error {
	if err := v.checkSubjectTable(session); err != nil {
		return err
	}
	return v.checkSourceTable(session)
}

func (v *validator) checkSubjectTable(session known) *Error {
	entries := v.f.Meta.Subjects
	next := v.subjects.first
	for i := range entries {
		entry := &entries[i]
		if entry.N != next {
			return refuse(RuleSubjectTable, TableSubjects, i, "the entries of the table are not numbered one after another")
		}
		if session.subject(entry.N) {
			return refuse(RuleSubjectTable, TableSubjects, i, "the session already holds the number of the entry")
		}
		if err := checkSubjectEntry(entry); err != nil {
			err.Field, err.Row = TableSubjects, i
			return err
		}
		next++
	}
	return nil
}

func (v *validator) checkSourceTable(session known) *Error {
	entries := v.f.Meta.Sources
	if len(entries) > 0 && v.schema.kind != KindLogs {
		return refuse(RuleSourceTable, TableSources, 0, "a frame that is not a logs frame has a table of log sources")
	}
	next := v.sources.first
	for i := range entries {
		entry := &entries[i]
		if entry.N != next {
			return refuse(RuleSourceTable, TableSources, i, "the entries of the table are not numbered one after another")
		}
		if session.source(entry.N) {
			return refuse(RuleSourceTable, TableSources, i, "the session already holds the number of the entry")
		}
		if err := checkSourceEntry(entry); err != nil {
			err.Field, err.Row = TableSources, i
			return err
		}
		if !v.hasSubject(session, entry.Subject) {
			return refuse(RuleSourceEntry, TableSources, i, "the entry names a subject that no table holds")
		}
		next++
	}
	return nil
}

// checkSubjectEntry checks an entry of the subject table by itself: a plugin id that has the bounds of an id, a subject
// that resourcev2.ValidateSubject accepts and the address key that its address has. It computes that key once.
func checkSubjectEntry(e *SubjectEntry) *Error {
	if err := checkSubjectText(e); err != nil {
		return err
	}
	key, err := entryKey(e)
	if err != nil {
		return err
	}
	if e.AddressKey != key {
		return refuseFrame(RuleAddressKey, "the address key of the entry is not the key of its address")
	}
	return nil
}

// checkSubjectText checks the plugin id and the subject of an entry, which is all of the entry that is text.
func checkSubjectText(e *SubjectEntry) *Error {
	if e.PluginID == "" {
		return refuseFrame(RuleSubjectEntry, "the plugin id of the entry is empty")
	}
	if err := refuseProviderText(RuleSubjectEntry, "", "the plugin id of the entry", e.PluginID, MaxIDBytes); err != nil {
		return err
	}
	// The caps of the wire come before the subject is walked, so that a subject that is over them costs what they allow.
	if err := checkSubjectCaps(&e.Subject); err != nil {
		return err
	}
	if err := resourcev2.ValidateSubject(e.Subject); err != nil {
		return refuseFrame(RuleSubjectEntry, "the subject of the entry is not valid or is over a limit")
	}
	return nil
}

// checkSubjectCaps checks what the resource identity leaves open and the signals wire bounds: the scope entries of the
// address, and the bytes of all the texts of the subject. The resource package bounds the whole address by 32 MiB,
// which is more than any answer holds.
func checkSubjectCaps(s *resourcev2.Subject) *Error {
	if ref := s.Reference; ref != nil && len(ref.Address.Scope) > MaxSubjectScope {
		return refuseFrame(RuleSubjectEntry, "the address of the subject has more scope entries than the cap allows")
	}
	if subjectEntrySize(&SubjectEntry{Subject: *s})-refWidth > MaxSubjectEntryBytes {
		return refuseFrame(RuleSubjectEntry, "the texts of the subject hold more bytes than the cap allows")
	}
	return nil
}

// entryKey returns the address key that an entry of a valid subject has: the key of the subject's address, and the
// empty text for a connection-wide subject, which has no address. It is the one place that a key is computed, which
// costs about a microsecond and many allocations.
func entryKey(e *SubjectEntry) (string, *Error) {
	ref := e.Subject.Reference
	if ref == nil {
		return "", nil
	}
	key, err := resourcev2.AddressKey(ref.Address)
	if err != nil {
		return "", refuseFrame(RuleSubjectEntry, "the address of the entry has no address key")
	}
	return key, nil
}

// ValidateSource checks an entry of the log source table by itself: an id that is not empty, is UTF-8 and is at most
// MaxSourceIDBytes, and labels that keep the caps of a source's labels. It checks no more than that, and not that the
// entry's subject exists or that it is numbered right. A host that meets an entry that fails drops that source and
// the lines that name it, and keeps the stream. The error is an *Error of the rule RuleSourceEntry.
func ValidateSource(e SourceEntry) error {
	if err := checkSourceEntry(&e); err != nil {
		return err
	}
	return nil
}

func checkSourceEntry(e *SourceEntry) *Error {
	if e.ID == "" {
		return refuseFrame(RuleSourceEntry, "the id of the log source is empty")
	}
	if err := refuseProviderText(RuleSourceEntry, "", "the id of the log source", e.ID, MaxSourceIDBytes); err != nil {
		return err
	}
	if problem := labelsProblem(e.Labels, MaxSourceLabelKeyBytes, MaxSourceLabelValueBytes); problem != "" {
		return refuseFrame(RuleSourceEntry, problem)
	}
	return nil
}

// labelsProblem says what is wrong with labels in a sentence, and returns the empty text when nothing is. Labels are at
// most MaxLabels, with keys that are not empty, not repeated and not one that a window would let through to the
// prototype of an object, and keys and values that are UTF-8, hold no character that the text rule refuses and have the
// caps given.
func labelsProblem(labels []Label, maxKey, maxValue int) string {
	if len(labels) > MaxLabels {
		return "there are more labels than the cap allows"
	}
	for i := range labels {
		key, value := labels[i].Key, labels[i].Value
		switch {
		case key == "":
			return "a label key is empty"
		case len(key) > maxKey:
			return "a label key is longer than its cap"
		case len(value) > maxValue:
			return "a label value is longer than its cap"
		case refusedLabelKey(key):
			return "a label key is one that is refused"
		case !utf8.ValidString(key) || !utf8.ValidString(value):
			return "a label is not valid UTF-8"
		case hasUnsafeRune(key) || hasUnsafeRune(value):
			return "a label has a control or format character"
		}
		for j := range i {
			if labels[j].Key == key {
				return "a label key is repeated"
			}
		}
	}
	return ""
}

// refusedLabelKey reports whether key is one of the keys that a window refuses, because an object that held it as a
// member would change its own prototype.
func refusedLabelKey(key string) bool {
	return key == "__proto__" || key == "constructor" || key == "prototype"
}
