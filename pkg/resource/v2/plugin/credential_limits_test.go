package plugin_test

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

func TestCredentialFieldByteLimits(t *testing.T) {
	c := newCredentialCases(t)
	for _, tc := range []struct {
		typ, prefix string
		tag         protowire.Number
		max         int
	}{
		{"Field", "x", 1, cw.MaxIDBytes}, {"Metadata", "", 2, cw.MaxLabelBytes}, {"Claim", "", 2, cw.MaxClaimBytes},
		{"FieldsEntry", "", 2, cw.MaxMaterialBytes}, {"Source", "", 2, cw.MaxHandleBytes},
		{"Pending", "", 1, cw.MaxPendingBytes}, {"IssueRequest", "", 7, cw.MaxPendingBytes},
		{"LeaseOperation", "", 8, cw.MaxPendingBytes}, {"Issued", "", 5, cw.MaxPrivateStateBytes},
		{"LeaseOperation", "", 5, cw.MaxPrivateStateBytes}, {"ImportRequest", "", 3, cw.MaxImportBytes},
		{"IssueRequest", "", 10, cw.MaxPromptAnswerBytes}, {"LeaseOperation", "", 11, cw.MaxPromptAnswerBytes},
		{"DeviceCode", "https://example.test/", 1, cw.MaxURLBytes}, {"ConnectionDraft", "", 3, cw.MaxURLBytes},
		{"Issued", "", 8, cw.MaxRevocationHandleBytes}, {"LeaseOperation", "", 12, cw.MaxRevocationHandleBytes},
	} {
		field := c.types[tc.typ].Descriptor().Fields().ByNumber(tc.tag).Name()
		t.Run(tc.typ+"/"+string(field), func(t *testing.T) {
			base := tc.prefix + strings.Repeat("x", tc.max-len(tc.prefix))
			c.check(t, tc.typ, replace(c.frames[tc.typ], tc.tag, text(tc.tag, base)), true)
			c.check(t, tc.typ, replace(c.frames[tc.typ], tc.tag, text(tc.tag, base+"x")), false)
		})
	}
}

func TestCredentialCollectionLimits(t *testing.T) {
	c := newCredentialCases(t)
	m := c.frames
	key := func(i int) string { return "entry" + strconv.Itoa(i) }
	named := func(name string) func(int) []byte {
		return func(i int) []byte { return replace(m[name], 1, text(1, key(i))) }
	}
	source := func(i int) []byte { return cat(text(1, key(i)), blob(2, []byte{0, byte(i)})) }
	draft := func(i int) []byte {
		if i == 0 {
			return m["CredentialDraft"] // Keep the "robot" local_key used by this result's connection.
		}
		return replace(m["CredentialDraft"], 1, text(1, key(i)))
	}
	claims := func(i int) []byte { return cat(text(1, "aud"), text(2, key(i))) }
	for _, tc := range []struct {
		typ    string
		tag    protowire.Number
		max    int
		member func(int) []byte
	}{
		{"Features", 2, cw.MaxFeatures, func(i int) []byte { return []byte("credential." + key(i) + ".v1") }},
		{"Slot", 2, cw.MaxTypes, func(i int) []byte { return []byte("ns." + key(i) + "/v1") }},
		{"Type", 3, cw.MaxMaterialFields, named("Field")}, {"Form", 1, cw.MaxMaterialFields, named("Field")},
		{"Issuer", 3, cw.MaxParentLeases, named("Slot")},
		{"Issuer", 5, 4, func(i int) []byte {
			return []byte([]string{"device-code", "open-url", "form-mfa", "approval-pending", "extra"}[i])
		}},
		{"Inventory", 2, cw.MaxTypes, func(i int) []byte { return replace(m["Type"], 1, text(1, "ns."+key(i)+"/v1")) }},
		{"Inventory", 3, cw.MaxIssuers, named("Issuer")}, {"Inventory", 4, cw.MaxSlots, named("Slot")},
		{"Material", 1, cw.MaxMaterialFields, named("FieldsEntry")},
		{"ConnectionDraft", 4, cw.MaxSlots, named("SlotDraftKeysEntry")}, {"Metadata", 5, cw.MaxClaims, claims},
		{"ImportDrafts", 2, 32, draft},
		{"ImportDrafts", 3, 32, func(int) []byte { return m["ConnectionDraft"] }},
		{"Candidates", 2, cw.MaxCandidates, named("Candidate")}, {"SourceSet", 4, cw.MaxSources, source},
		{"IssueRequest", 5, cw.MaxParentLeases, source}, {"IssueRequest", 8, cw.MaxClaims, claims},
		{"LeaseOperation", 9, cw.MaxParentLeases, source},
		{"Envelope", 10, cw.MaxParentLeases, func(i int) []byte { return []byte{0, byte(i)} }},
	} {
		field := c.types[tc.typ].Descriptor().Fields().ByNumber(tc.tag).Name()
		t.Run(tc.typ+"/"+string(field), func(t *testing.T) {
			frame := replace(m[tc.typ], tc.tag)
			for i := range tc.max {
				frame = append(frame, blob(tc.tag, tc.member(i))...)
			}
			c.check(t, tc.typ, frame, true)
			c.check(t, tc.typ, cat(frame, blob(tc.tag, tc.member(tc.max))), false)
			// Over-count must not be the only reason to reject a duplicate key.
			if tc.typ != "ImportDrafts" || tc.tag != 3 {
				same := blob(tc.tag, tc.member(0))
				c.check(t, tc.typ, replace(m[tc.typ], tc.tag, same, same), false)
			}
		})
	}
	// Reserved authority fields refuse even one item, and can never bypass the ceiling.
	for _, reserved := range []struct {
		tag   protowire.Number
		count int
	}{{12, cw.MaxPrincipalChain}, {15, cw.MaxScopeEntries}} {
		c.check(t, "Envelope", cat(m["Envelope"], bytes.Repeat(blob(reserved.tag, nil), reserved.count+1)), false)
	}
}

func sizedMaterial(t *testing.T, size int) []byte {
	t.Helper()
	full := make([]byte, cw.MaxMaterialBytes)
	var prefix []byte
	entry := func(i int, value []byte) []byte { return blob(1, cat(text(1, "k"+strconv.Itoa(i)), blob(2, value))) }
	const entries = cw.MaxFrameBytes / cw.MaxMaterialBytes
	for i := range entries - 1 {
		prefix = append(prefix, entry(i, full)...)
	}
	last := len(full)
	for range 4 { // At most two nested length-prefix widths change when shortening the last value.
		frame := cat(prefix, entry(entries, full[:last]))
		if len(frame) == size {
			return frame
		}
		last += size - len(frame)
	}
	t.Fatal("could not construct boundary frame")
	return nil
}

func TestCredentialAggregateBudgets(t *testing.T) {
	c := newCredentialCases(t)
	c.check(t, "Material", sizedMaterial(t, cw.MaxFrameBytes), true)
	c.check(t, "Material", sizedMaterial(t, cw.MaxFrameBytes+1), false)

	// One candidate + its metadata + 32 claims = 34 nodes. No individual list
	// or text limit triggers. Refuse the first candidate that exceeds the tree budget.
	meta := cat(text(1, "core.basic/v1"), text(2, "x"))
	for i := range cw.MaxClaims {
		meta = append(meta, blob(5, cat(text(1, "k"), text(2, strconv.Itoa(i))))...)
	}
	frame := uintField(1, 1)
	const candidateNodes = 2 + cw.MaxClaims
	for i := range (cw.MaxFrameNodes-1)/candidateNodes + 1 {
		before := len(frame)
		frame = append(frame, blob(2, cat(text(1, strconv.Itoa(i)), blob(2, meta)))...)
		if 1+(i+1)*candidateNodes > cw.MaxFrameNodes {
			c.check(t, "Candidates", frame[:before], true)
			c.check(t, "Candidates", frame, false)
			break
		}
	}

	// One issuer with 16 input slots, each accepting 64 tiny exact type IDs.
	// The field budget triggers well before the node, frame or per-list ceiling.
	var types []byte
	for i := range cw.MaxTypes {
		types = append(types, text(2, "a.b/v"+strconv.Itoa(i+1))...)
	}
	var inputs []byte
	for i := range cw.MaxParentLeases {
		inputs = append(inputs, blob(3, cat(text(1, "s"+strconv.Itoa(i)), types))...)
	}
	frame = uintField(1, 1)
	const issuerFields = 4 + cw.MaxParentLeases*(2+cw.MaxTypes)
	for i := range (cw.MaxFrameFields-1)/issuerFields + 1 {
		issuer := cat(text(1, "i"+strconv.Itoa(i)), text(2, "a.b/v1"), inputs, text(4, "ttl-bound"))
		before := len(frame)
		frame = append(frame, blob(3, issuer)...)
		if 1+(i+1)*issuerFields > cw.MaxFrameFields {
			c.check(t, "Inventory", frame[:before], true)
			c.check(t, "Inventory", frame, false)
			break
		}
	}
}
