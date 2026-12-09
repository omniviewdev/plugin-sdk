package plugin_test

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestCredentialRequiredFields(t *testing.T) {
	c := newCredentialCases(t)
	// Version omissions are exercised for every RPC type by TestCredentialFrames.
	for name, required := range map[string][]protowire.Number{
		"BindRequest": {2, 3}, "Slot": {1, 2}, "Field": {1}, "Choice": {1, 2}, "FieldGroup": {1, 2}, "Type": {1},
		"Issuer": {1, 2, 4},
		"Claim":  {1, 2}, "PrivilegeTier": {1}, "Metadata": {1, 2}, "FieldsEntry": {1, 2},
		"TypedMaterial": {2, 3}, "Description": {2}, "ImportRequest": {2, 3},
		"CredentialDraft": {1, 2, 3}, "ConnectionDraft": {1, 2}, "SlotDraftKeysEntry": {1, 2},
		"DiscoveryRequest": {2}, "Candidate": {1, 2}, "Source": {1, 2}, "SourceSet": {2, 3},
		"SourceRequest": {2}, "Rejection": {2, 3, 4, 5}, "IssueRequest": {2, 3, 4}, "Expiry": {1},
		"Issued": {1, 2}, "Pending": {1, 2}, "IssueResult": {2}, "LeaseOperation": {2, 3, 4, 6},
		"Observation": {2, 3}, "IssuerRef": {1, 2}, "Principal": {1, 2}, "HolderBinding": {1, 2},
		"Envelope": {1, 2, 3, 4, 5, 9, 14}, "LeaseReply": {2, 3}, "Replacement": {2, 3},
		"DeviceCode": {1, 2}, "OpenURL": {1, 2}, "Form": {1}, "PromptRequest": {2, 3},
		"PromptReply": {2}, "CredentialFailure": {1},
	} {
		for _, tag := range required {
			field := c.types[name].Descriptor().Fields().ByNumber(tag)
			t.Run(name+"/"+string(field.Name()), func(t *testing.T) {
				c.check(t, name, replace(c.frames[name], tag), false)
			})
		}
	}
	c.check(t, "Inventory", c.frames["Version"], false)
}

func TestCredentialRawSelectionsAndScalars(t *testing.T) {
	c := newCredentialCases(t)
	m := c.frames
	for _, tc := range []struct {
		name string
		typ  string
		raw  []byte
	}{
		{"wrong wire type", "Version", blob(1, nil)},
		{"truncated varint", "Version", []byte{8, 128}},
		{"overlong varint", "Version", []byte{8, 129, 0}},
		{"overlong tag", "Version", []byte{136, 0, 1}},
		{"truncated length", "SourceRequest", cat(m["Version"], []byte{18, 2, 1})},
		{"overlong length", "SourceRequest", cat(m["Version"], []byte{18, 129, 0, 1})},
		{"unknown nested", "LeaseReply", replace(m["LeaseReply"], 2, blob(2, cat(m["Envelope"], text(63, "CANARY"))))},
		{"nested singular twice", "TypedMaterial", cat(m["TypedMaterial"], blob(3, m["Material"]))},
		{"two expiry kinds", "LeaseReply", replace(m["LeaseReply"], 2, blob(2, replace(m["Envelope"], 5,
			blob(5, cat(blob(2, nil), blob(3, nil))))))},
		{"same expiry twice", "Expiry", cat(m["Expiry"], m["Expiry"])},
		{"two outcomes", "IssueResult", cat(m["IssueResult"], blob(3, m["Pending"]))},
		{"two prompts", "PromptRequest", cat(m["PromptRequest"], blob(6, nil))},
		{"empty marker carries fields", "Expiry", blob(3, text(1, "CANARY"))},
		{"nonboolean", "BindRequest", replace(m["BindRequest"], 3, uintField(3, 2))},
		{"false authentication", "BindRequest", replace(m["BindRequest"], 3, uintField(3, 0))},
		{"no broker", "BindRequest", replace(m["BindRequest"], 2, uintField(2, 0))},
		{"overflowing broker", "BindRequest", replace(m["BindRequest"], 2, uintField(2, 1<<32))},
		{"zero lease revision", "Envelope", replace(m["Envelope"], 4, uintField(4, 0))},
		{"zero binding revision", "SourceSet", replace(m["SourceSet"], 3, uintField(3, 0))},
		{"invalid timestamp", "Expiry", blob(1, uintField(2, 1000000000))},
		{"timestamp seconds above year 9999", "Expiry", blob(1, uintField(1, 253402300800))},
		{"timestamp seconds before year 1", "Expiry", blob(1, uintField(1, ^uint64(62135596800)))},
		{"zero retry", "Pending", replace(m["Pending"], 2, blob(2, nil))},
		{"negative ttl", "Issued", replace(m["Issued"], 6, blob(6, uintField(1, ^uint64(0))))},
		{"invalid duration", "Issued", replace(m["Issued"], 6, blob(6, uintField(2, 1000000000)))},
		{"duration seconds outside protobuf range", "Pending",
			replace(m["Pending"], 2, blob(2, uintField(1, 315576000001)))},
		{"mixed-sign duration", "Pending",
			replace(m["Pending"], 2, blob(2, cat(uintField(1, 1), uintField(2, ^uint64(0)))))},
		{"invalid UTF-8", "Metadata", replace(m["Metadata"], 2, blob(2, []byte{255}))},
		{"control in label", "Metadata", replace(m["Metadata"], 2, text(2, "CANARY\n"))},
		{"invisible claim", "Claim", replace(m["Claim"], 2, text(2, "CANARY\u202e"))},
		{"malformed type", "TypedMaterial", replace(m["TypedMaterial"], 2, text(2, "vendor.type/v01"))},
		{"unknown core type", "Slot", replace(m["Slot"], 2, text(2, "core.fake/v1"))},
		{"core schema declaration", "Type", replace(m["Type"], 1, text(1, "core.bearer/v1"))},
		{"empty optional base", "Type", replace(m["Type"], 2, blob(2, nil))},
		{"bad slot", "Source", replace(m["Source"], 1, text(1, "../api"))},
		{"bad schema field", "FieldsEntry", replace(m["FieldsEntry"], 1, text(1, "private key"))},
		{"bad issuer", "DiscoveryRequest", replace(m["DiscoveryRequest"], 2, text(2, "CANARY!"))},
		{"bad feature", "Features", replace(m["Features"], 2, text(2, "credential.CANARY.v1"))},
		{"bad revocation class", "Issuer", replace(m["Issuer"], 4, text(4, "local"))},
		{"verified without revoke", "Issuer", replace(m["Issuer"], 7, uintField(7, 0))},
		{"verified without observe", "Issuer", replace(m["Issuer"], 8)},
		{"explicit without revoke", "Issuer", replace(replace(m["Issuer"], 4, text(4, "explicit")), 7)},
		{"unknown interaction", "Issuer", replace(m["Issuer"], 5, text(5, "stdin"))},
		{"reserved injected", "Envelope", replace(m["Envelope"], 14, text(14, "injected"))},
		{"reserved identity", "Envelope", replace(m["Envelope"], 14, text(14, "identity"))},
		{"unknown delivery", "Envelope", replace(m["Envelope"], 14, text(14, "bearer"))},
		{"empty source", "SourceRequest", replace(m["SourceRequest"], 2, blob(2, nil))},
		{"empty continuation", "Pending", replace(m["Pending"], 1, blob(1, nil))},
		{"arbitrary observation", "Observation", replace(m["Observation"], 2, text(2, "CANARY"))},
		{"arbitrary rejection", "Rejection", replace(m["Rejection"], 5, text(5, "CANARY"))},
		{"arbitrary disposition", "PromptReply", replace(m["PromptReply"], 2, text(2, "CANARY"))},
		{"arbitrary status", "Replacement", replace(m["Replacement"], 3, text(3, "CANARY"))},
		{"arbitrary failure", "CredentialFailure", replace(m["CredentialFailure"], 1, text(1, "CANARY"))},
		{"issuer suggestion without access failure", "CredentialFailure",
			replace(m["CredentialFailure"], 1, text(1, "CREDENTIAL_REQUIRED"))},
		{"prose in issuer plugin ID", "IssuerRef", replace(m["IssuerRef"], 1, text(1, "CANARY provider response"))},
		{"cleartext prompt origin", "DeviceCode", replace(m["DeviceCode"], 1, text(1, "http://example.test"))},
		{"userinfo in prompt URI", "OpenURL", replace(m["OpenURL"], 1, text(1, "https://CANARY@example.test"))},
		{"relative prompt URI", "OpenURL", replace(m["OpenURL"], 1, text(1, "/authorize"))},
		{"fragment in prompt URI", "OpenURL", replace(m["OpenURL"], 1, text(1, "https://example.test/#CANARY"))},
		{"map key missing", "Material", blob(1, text(2, "CANARY"))},
		{"map value missing", "Material", blob(1, text(1, "token"))},
		{"reordered map duplicate", "Material", cat(m["Material"], blob(1, cat(text(2, "other"), text(1, "token_value"))))},
		{"reordered claim duplicate", "Metadata",
			cat(m["Metadata"], blob(5, cat(text(2, "registry.example.test"), text(1, "aud"))))},
		{"revised slot duplicate", "SourceSet", cat(m["SourceSet"], blob(4, cat(text(2, "other"), text(1, "api"))))},
		{"parent duplicate", "Envelope", cat(m["Envelope"], blob(10, []byte{0, 1}))},
		{"duplicate feature", "Features", cat(m["Features"], text(2, "credential.material.v1"))},
	} {
		t.Run(tc.name, func(t *testing.T) { c.check(t, tc.typ, tc.raw, false) })
	}
	for _, tag := range []protowire.Number{11, 12, 13, 15, 16} {
		f := c.types["Envelope"].Descriptor().Fields().ByNumber(tag)
		t.Run("reserved/"+string(f.Name()), func(t *testing.T) {
			c.check(t, "Envelope", cat(m["Envelope"], blob(tag, nil)), false)
			c.check(t, "Envelope", cat(m["Envelope"], text(tag, "CANARY")), false)
		})
	}
}

func TestCredentialOtherAdmittedVariants(t *testing.T) {
	c := newCredentialCases(t)
	m := c.frames
	for _, raw := range [][]byte{blob(1, nil), blob(2, nil), blob(3, nil)} {
		c.check(t, "Expiry", raw, true)
	}
	c.check(t, "IssueResult", cat(m["Version"], blob(3, m["Pending"])), true)
	for i, name := range []string{"DeviceCode", "OpenURL", "Form", "ApprovalPending"} {
		c.check(t, "PromptRequest", cat(m["Version"], text(2, "op"), blob(protowire.Number(3+i), m[name])), true)
	}
	for _, code := range []string{"CREDENTIAL_REQUIRED", "REAUTHENTICATION_REQUIRED", "ACCESS_REQUIRED"} {
		c.check(t, "CredentialFailure", cat(text(1, code), text(2, "api")), true)
	}
	for _, class := range []string{"ttl-bound", "explicit", "verified"} {
		c.check(t, "Issuer", replace(m["Issuer"], 4, text(4, class)), true)
	}
	for _, status := range strings.Fields("UNBOUND ISSUING ACTIVE NEEDS_INTERACTION PENDING_APPROVAL " +
		"REFRESHING EXPIRED REVOKING REVOKED REVOKE_UNVERIFIED") {
		c.check(t, "Replacement", replace(m["Replacement"], 3, text(3, status)), true)
	}
	for _, outcome := range strings.Fields("active revoked unknown unavailable") {
		c.check(t, "Observation", replace(m["Observation"], 2, text(2, outcome)), true)
	}
	for _, disposition := range strings.Fields("presented denied cancelled") {
		c.check(t, "PromptReply", replace(m["PromptReply"], 2, text(2, disposition)), true)
	}
	// An empty set clears the binding. Material schema checks belong to Validate.
	c.check(t, "SourceSet", replace(m["SourceSet"], 4), true)
	c.check(t, "CredentialDraft", replace(m["CredentialDraft"], 3, blob(3, nil)), true)
	c.check(t, "Material", blob(1, replace(m["FieldsEntry"], 2, blob(2, nil))), true)
	c.check(t, "Field", replace(m["Field"], 4, blob(4, nil)), true)
	c.check(t, "Metadata", replace(m["Metadata"], 4, blob(4, nil)), true)
	c.check(t, "IssueRequest", replace(m["IssueRequest"], 7, blob(7, nil)), true)
	c.check(t, "ConnectionDraft", replace(m["ConnectionDraft"], 3), true)
}

func TestCredentialFailureSlots(t *testing.T) {
	c := newCredentialCases(t)
	for _, code := range []string{"CREDENTIAL_REQUIRED", "REAUTHENTICATION_REQUIRED", "ACCESS_REQUIRED"} {
		slotOptional := code != "CREDENTIAL_REQUIRED"
		c.check(t, "CredentialFailure", text(1, code), slotOptional)
		c.check(t, "CredentialFailure", cat(text(2, ""), text(1, code)), slotOptional)
		c.check(t, "CredentialFailure", cat(text(2, "input"), text(1, code)), true)
		c.check(t, "CredentialFailure", cat(text(1, code), text(2, "not/a/slot")), false)
	}
}

func TestCredentialSourceReferences(t *testing.T) {
	c := newCredentialCases(t)
	for _, tc := range []struct {
		name string
		tag  protowire.Number
	}{{"SourceSet", 4}, {"IssueRequest", 5}, {"LeaseOperation", 9}} {
		t.Run(tc.name, func(t *testing.T) {
			ref := []byte{0, 255, 0, 1}
			first := blob(tc.tag, cat(text(1, "first"), blob(2, ref)))
			frame := cat(replace(c.frames[tc.name], tc.tag), first)
			c.check(t, tc.name, cat(frame, blob(tc.tag, cat(blob(2, ref), text(1, "second")))), false)
			other := []byte{0, 255, 0, 2}
			c.check(t, tc.name, cat(frame, blob(tc.tag, cat(blob(2, other), text(1, "first")))), false)
			c.check(t, tc.name, cat(frame, blob(tc.tag, cat(blob(2, other), text(1, "second")))), true)
		})
	}
}

func TestCredentialImportDraftReferences(t *testing.T) {
	c := newCredentialCases(t)
	m := c.frames
	credential := blob(2, m["CredentialDraft"])
	connection := func(key string) []byte {
		entry := cat(text(2, key), text(1, "api")) // Reverse map-entry field order, too.
		return blob(3, replace(m["ConnectionDraft"], 4, blob(4, entry)))
	}
	v := m["Version"]
	for _, tc := range []struct {
		name string
		raw  []byte
		ok   bool
	}{
		{"empty", v, true},
		{"declaration later", cat(v, connection("robot"), credential), true},
		{"many connections share draft", cat(v, connection("robot"), credential, connection("robot")), true},
		{"no credential drafts", cat(v, connection("missing")), false},
		{"not in result", cat(v, connection("CANARY"), credential), false},
		{"last connection has dangling target", cat(v, connection("robot"), credential, connection("CANARY")), false},
		{"duplicate credential draft key", cat(v, credential, connection("robot"), credential), false},
	} {
		t.Run(tc.name, func(t *testing.T) { c.check(t, "ImportDrafts", tc.raw, tc.ok) })
	}
}

func TestCredentialDraftEndpoint(t *testing.T) {
	c := newCredentialCases(t)
	for _, tc := range []struct {
		endpoint string
		ok       bool
	}{
		{"postgres://u:CANARY@db.example.test:5432/app", false},
		{"https://username@example.test", false},
		{"//user%3Aname@host/path", false},
		{"ssh://@host", false},
		{"ssh://u:CANARY@host:not-a-port", false},
		{"custom://u:CANARY@host/%broken", false},
		{"postgres://db.example.test:5432/app", true},
		{"unix:///var/run/native.sock", true},
		{"local profile (native)", true},
		{"https://example.test/a@b", true},
		{"native/profile//label@host", true},
		{"opaque:value://label@host", true},
	} {
		c.check(t, "ConnectionDraft", replace(c.frames["ConnectionDraft"], 3, text(3, tc.endpoint)), tc.ok)
	}
}

func TestCredentialURLPadding(t *testing.T) {
	c := newCredentialCases(t)
	for _, tc := range []struct {
		name string
		tag  protowire.Number
	}{{"ConnectionDraft", 3}, {"DeviceCode", 1}, {"OpenURL", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, value := range []string{
				" https://reader@example.test ", " //reader@example.test ",
				" https://example.test", "https://example.test/path ",
				"\t\rhttps://reader@example.test", "https://example.test/\x7f",
				"\x00https://reader@example.test", "\u00a0https://example.test", "https://example.test\u2002",
				" native endpoint ", "native endpoint\n",
			} {
				c.check(t, tc.name, replace(c.frames[tc.name], tc.tag, text(tc.tag, value)), false)
			}
			c.check(t, tc.name, replace(c.frames[tc.name], tc.tag, text(tc.tag, "https://example.test/path")), true)
		})
	}
}
