package plugin_test

import (
	"strconv"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

// The fields added after the first release are admitted by the byte-level policy with their own
// limits, and the field numbers after them stay closed, so the strict wire still refuses what no
// version defines. Whether a peer may use a field at all is a question of negotiation, answered above
// the codec; these rows only fix what the codec admits.
func TestCredentialExtensionFields(t *testing.T) {
	c := newCredentialCases(t)
	f := c.frames
	// Members of a list are distinct: the wire refuses a repeated one, as it does for every other list.
	distinct := func(n int, tag protowire.Number, member func(int) []byte) []byte {
		var out []byte
		for i := range n {
			out = append(out, blob(tag, member(i))...)
		}
		return out
	}
	claim := func(i int) []byte { return cat(text(1, "aud"), text(2, "host"+strconv.Itoa(i))) }
	parameter := func(i int) []byte { return replace(f["Field"], 1, text(1, "entry"+strconv.Itoa(i))) }
	badKind := cat(text(1, "kind\nbreak"), text(2, "registry.example.test"))
	badValue := cat(text(1, "aud"), text(2, "line\nbreak"))
	for _, tc := range []struct {
		name, message string
		frame         []byte
		accept        bool
	}{
		{"issuer parameter", "Issuer", cat(f["Issuer"], blob(9, f["Field"])), true},
		{"issuer with the most parameters", "Issuer", cat(f["Issuer"], distinct(16, 9, parameter)), true},
		{"issuer with too many parameters", "Issuer", cat(f["Issuer"], distinct(17, 9, parameter)), false},
		{"issuer repeating a parameter", "Issuer", cat(f["Issuer"], blob(9, f["Field"]), blob(9, f["Field"])), false},
		{"issuer parameter which is not a field", "Issuer", cat(f["Issuer"], blob(9, []byte{255})), false},
		{"issuer field after the presentation", "Issuer", cat(f["Issuer"], text(14, "x")), false},

		{"issue request parameters", "IssueRequest", cat(f["IssueRequest"], blob(11, f["Material"])), true},
		{"issue request with repeated parameters", "IssueRequest",
			cat(f["IssueRequest"], blob(11, f["Material"]), blob(11, f["Material"])), false},
		{"issue request parameters which are not material", "IssueRequest",
			cat(f["IssueRequest"], blob(11, []byte{255})), false},
		{"issue request field after the parameters", "IssueRequest", cat(f["IssueRequest"], text(12, "x")), false},
		{"lease operation revocation handle", "LeaseOperation", cat(f["LeaseOperation"], text(12, "handle")), true},
		{"lease operation with an empty revocation handle", "LeaseOperation",
			cat(f["LeaseOperation"], blob(12, nil)), true},
		{"lease operation repeating its revocation handle", "LeaseOperation",
			cat(f["LeaseOperation"], text(12, "one"), text(12, "two")), false},
		{"lease operation revocation handle which is not bytes", "LeaseOperation",
			cat(f["LeaseOperation"], uintField(12, 1)), false},
		{"lease operation field after the revocation handle", "LeaseOperation",
			cat(f["LeaseOperation"], text(13, "x")), false},

		{"issued audience", "Issued", cat(f["Issued"], blob(7, f["Claim"])), true},
		{"issued with the most audience claims", "Issued", cat(f["Issued"], distinct(32, 7, claim)), true},
		{"issued with too many audience claims", "Issued", cat(f["Issued"], distinct(33, 7, claim)), false},
		{"issued repeating an audience claim", "Issued",
			cat(f["Issued"], blob(7, f["Claim"]), blob(7, f["Claim"])), false},
		{"issued audience with a malformed kind", "Issued", cat(f["Issued"], blob(7, badKind)), false},
		{"issued audience with a multi-line value", "Issued", cat(f["Issued"], blob(7, badValue)), false},
		{"issued revocation handle", "Issued", cat(f["Issued"], text(8, "handle")), true},
		{"issued with an empty revocation handle", "Issued", cat(f["Issued"], blob(8, nil)), true},
		{"issued repeating its revocation handle", "Issued", cat(f["Issued"], text(8, "one"), text(8, "two")), false},
		{"issued revocation handle which is not bytes", "Issued", cat(f["Issued"], uintField(8, 1)), false},
		{"issued unrevocable statement", "Issued", cat(f["Issued"], uintField(9, 1)), true},
		{"issued unrevocable statement which is not a boolean", "Issued", cat(f["Issued"], uintField(9, 2)), false},
		{"issued unrevocable statement which is not a varint", "Issued", cat(f["Issued"], text(9, "x")), false},
		{"issued repeating its unrevocable statement", "Issued",
			cat(f["Issued"], uintField(9, 1), uintField(9, 1)), false},
		{"issued field after the unrevocable statement", "Issued", cat(f["Issued"], text(10, "x")), false},

		{"source request target", "SourceRequest", cat(f["SourceRequest"], blob(3, f["Claim"])), true},
		{"source request with the most target claims", "SourceRequest",
			cat(f["SourceRequest"], distinct(32, 3, claim)), true},
		{"source request with too many target claims", "SourceRequest",
			cat(f["SourceRequest"], distinct(33, 3, claim)), false},
		{"source request repeating a target claim", "SourceRequest",
			cat(f["SourceRequest"], blob(3, f["Claim"]), blob(3, f["Claim"])), false},
		{"source request target with a malformed kind", "SourceRequest",
			cat(f["SourceRequest"], blob(3, badKind)), false},
		{"source request target with a multi-line value", "SourceRequest",
			cat(f["SourceRequest"], blob(3, badValue)), false},
		{"source request field after the target", "SourceRequest", cat(f["SourceRequest"], text(4, "x")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.check(t, tc.message, tc.frame, tc.accept)
		})
	}
}
