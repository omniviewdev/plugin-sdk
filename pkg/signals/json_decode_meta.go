package signals

import (
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// meta reads what the frame says of itself. Its status is the one member that a frame must have.
func (d *jsonDecoder) meta(m *Meta) {
	haveStatus := false
	keys := []string{
		metaStatus, metaMessage, metaSource, metaSubjects, metaSources, metaWindow, metaObservedAt, metaIdentityScope,
		metaSeq, metaTruncated,
	}
	d.object(keys, func(key string) {
		switch key {
		case metaStatus:
			m.Status, haveStatus = d.status(), true
		case metaMessage:
			m.Message = d.str()
		case metaSource:
			m.Source = d.source()
		case metaSubjects:
			m.Subjects = d.subjects()
		case metaSources:
			m.Sources = d.sources()
		case metaWindow:
			m.Window = d.window()
		case metaObservedAt:
			observed := d.safeInteger(RuleObservedAt, "", NoRow)
			m.ObservedAt = &observed
		case metaIdentityScope:
			m.IdentityScope = d.identityScope()
		case metaSeq:
			seq := d.unsigned(RuleSafeInt, "", NoRow, MaxSafeInt)
			m.Seq = &seq
		case metaTruncated:
			m.Truncated = d.truncation()
		}
	})
	if d.err == nil && !haveStatus {
		d.fail("the meta has no status")
	}
}

func (d *jsonDecoder) status() Status {
	s := Status(d.str())
	if d.err == nil && s.Code() == 0 {
		d.failRule(RuleStatus, "", NoRow, "the status of the frame is not a status")
	}
	return s
}

func (d *jsonDecoder) identityScope() IdentityScope {
	s := IdentityScope(d.str())
	if d.err == nil && s.Code() == 0 {
		d.failRule(RuleIdentityScope, "", NoRow, "the identity scope of the frame is not an identity scope")
	}
	return s
}

func (d *jsonDecoder) source() Source {
	var s Source
	d.object([]string{
		metaPluginID, metaConnectionID, metaProviderID, metaDatasourceUID, metaDatasourceKind, metaNative,
	}, func(key string) {
		switch key {
		case metaPluginID:
			s.PluginID = d.str()
		case metaConnectionID:
			s.ConnectionID = d.str()
		case metaProviderID:
			s.ProviderID = d.str()
		case metaDatasourceUID:
			s.DatasourceUID = d.str()
		case metaDatasourceKind:
			s.DatasourceKind = d.str()
		case metaNative:
			d.skipSpace()
			s.Native = d.boolean()
		}
	})
	return s
}

func (d *jsonDecoder) window() *Window {
	var w Window
	haveFrom, haveTo := false, false
	d.object([]string{metaFrom, metaTo, metaStep}, func(key string) {
		switch key {
		case metaFrom:
			w.From, haveFrom = d.safeInteger(RuleWindow, "", NoRow), true
		case metaTo:
			w.To, haveTo = d.safeInteger(RuleWindow, "", NoRow), true
		case metaStep:
			w.Step = d.safeInteger(RuleWindow, "", NoRow)
		}
	})
	if d.err == nil && (!haveFrom || !haveTo) {
		d.fail("a window has no start or no end")
	}
	return &w
}

// truncation reads the truncation as it came, so that Validate refuses a flag that disagrees with the causes, and a
// word that is not a cause is refused here, because it has no place in a list of causes.
func (d *jsonDecoder) truncation() Truncation {
	var t Truncation
	haveFlag := false
	d.object([]string{metaTruncated, metaCauses}, func(key string) {
		switch key {
		case metaTruncated:
			d.skipSpace()
			t.Truncated, haveFlag = d.boolean(), true
		case metaCauses:
			d.array(func(i int) {
				if i >= len(Causes()) {
					d.failRule(RuleTruncated, "", NoRow, "the frame has more causes of truncation than there are causes")
					return
				}
				cause := Cause(d.str())
				if d.err == nil && cause.Code() == 0 {
					d.failRule(RuleTruncated, "", NoRow, "a cause of the truncation is not a cause")
				}
				t.Causes = append(t.Causes, cause)
			})
		}
	})
	if d.err == nil && !haveFlag {
		d.fail("a truncation has no flag")
	}
	return t
}

// labels reads labels as [key,value] pairs, at most MaxLabels, which is checked as each is read.
func (d *jsonDecoder) labels(rule Rule, role string) []Label {
	var out []Label
	d.array(func(i int) {
		if i >= MaxLabels {
			d.failRule(rule, role, NoRow, "there are more labels than the cap allows")
			return
		}
		var pair [2]string
		n := 0
		d.array(func(j int) {
			if j >= len(pair) {
				d.fail("a label has more than a key and a value")
				return
			}
			pair[j] = d.str()
			n++
		})
		if d.err == nil && n != len(pair) {
			d.fail("a label has no key or no value")
		}
		out = append(out, Label{Key: pair[0], Value: pair[1]})
	})
	return out
}

func (d *jsonDecoder) subjects() []SubjectEntry {
	var out []SubjectEntry
	d.array(func(i int) {
		if i >= MaxTableEntries {
			d.failRule(RuleTableSize, TableSubjects, i, "a table of the frame has more entries than the cap allows")
			return
		}
		out = append(out, d.subjectEntry())
	})
	return out
}

func (d *jsonDecoder) subjectEntry() SubjectEntry {
	var e SubjectEntry
	d.textLeft = MaxSubjectEntryBytes
	haveN, haveRoute := false, false
	d.object([]string{metaN, metaPluginID, metaRoute, metaReference, metaPart, metaAddressKey}, func(key string) {
		switch key {
		case metaN:
			e.N, haveN = d.unsigned32(RuleSubjectTable, TableSubjects, NoRow), true
		case metaPluginID:
			e.PluginID = d.str()
		case metaRoute:
			e.Subject.Route.Connection = d.route()
			haveRoute = true
		case metaReference:
			reference := d.reference()
			e.Subject.Reference = &reference
		case metaPart:
			e.Subject.Part = d.part()
		case metaAddressKey:
			e.AddressKey = d.strWithin(maxAddressKeyWireBytes)
		}
	})
	if d.err == nil && (!haveN || !haveRoute) {
		d.fail("an entry of the subject table has no number or no route")
	}
	if d.err == nil {
		if err := checkSubjectCaps(&e.Subject); err != nil {
			d.failRule(err.Rule, TableSubjects, NoRow, err.Detail)
		}
	}
	return e
}

func (d *jsonDecoder) route() string {
	var connection string
	d.object([]string{metaConnection}, func(_ string) { connection = d.subjectStr() })
	return connection
}

func (d *jsonDecoder) part() *resourcev2.Part {
	var p resourcev2.Part
	d.object([]string{metaKind, metaName}, func(key string) {
		if key == metaKind {
			p.Kind = d.subjectStr()
		} else {
			p.Name = d.subjectStr()
		}
	})
	return &p
}

func (d *jsonDecoder) reference() resourcev2.ResourceReference {
	var r resourcev2.ResourceReference
	d.object([]string{metaAddress, metaIncarnate}, func(key string) {
		if key == metaAddress {
			r.Address = d.address()
			return
		}
		incarnation := d.subjectStr()
		r.Incarnation = &incarnation
	})
	return r
}

func (d *jsonDecoder) address() resourcev2.ResourceAddress {
	var a resourcev2.ResourceAddress
	d.object([]string{metaProvider, metaAuthority, metaType, metaScope, metaID}, func(key string) {
		switch key {
		case metaProvider:
			a.Provider = d.subjectStr()
		case metaAuthority:
			a.Authority = d.subjectStr()
		case metaType:
			a.Type = d.subjectStr()
		case metaScope:
			a.Scope = d.scope()
		case metaID:
			a.ID = d.subjectStr()
		}
	})
	return a
}

func (d *jsonDecoder) scope() []resourcev2.ScopeEntry {
	var out []resourcev2.ScopeEntry
	d.array(func(i int) {
		if i >= MaxSubjectScope {
			d.failRule(RuleSubjectEntry, TableSubjects, NoRow,
				"the address of a subject has more scope entries than the cap allows")
			return
		}
		var entry resourcev2.ScopeEntry
		d.object([]string{metaDimension, metaValue}, func(key string) {
			if key == metaDimension {
				entry.Dimension = d.subjectStr()
			} else {
				entry.Value = d.subjectStr()
			}
		})
		out = append(out, entry)
	})
	return out
}

func (d *jsonDecoder) sources() []SourceEntry {
	var out []SourceEntry
	d.array(func(i int) {
		if i >= MaxTableEntries {
			d.failRule(RuleTableSize, TableSources, i, "a table of the frame has more entries than the cap allows")
			return
		}
		out = append(out, d.sourceEntry(i))
	})
	return out
}

func (d *jsonDecoder) sourceEntry(row int) SourceEntry {
	var e SourceEntry
	haveN, haveID, haveSubject := false, false, false
	keys := []string{metaN, metaID, metaSubject, metaLabels, metaTimesAreSource}
	d.object(keys, func(key string) {
		switch key {
		case metaN:
			e.N, haveN = d.unsigned32(RuleSourceTable, TableSources, row), true
		case metaID:
			e.ID, haveID = d.str(), true
		case metaSubject:
			e.Subject, haveSubject = d.unsigned32(RuleSourceEntry, TableSources, row), true
		case metaLabels:
			e.Labels = d.labels(RuleSourceEntry, TableSources)
		case metaTimesAreSource:
			d.skipSpace()
			e.TimesAreSource = d.boolean()
		}
	})
	if d.err == nil && (!haveN || !haveID || !haveSubject) {
		d.fail("an entry of the log source table has no number, id or subject")
	}
	return e
}
