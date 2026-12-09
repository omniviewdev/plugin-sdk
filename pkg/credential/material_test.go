package credential //nolint:testpackage // The canonical schema and its ownership contract are package-private.

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// schemaOf keeps what a material check reads. The presentation of the canonical fields is pinned by
// the tests of CanonicalTypes.
func schemaOf(fields []Field) []Field {
	out := make([]Field, len(fields))
	for i, f := range fields {
		out[i] = Field{Name: f.Name, Secret: f.Secret, Required: f.Required, Format: f.Format, Multiline: f.Multiline}
	}
	return out
}

func TestCanonicalMaterialSchemas(t *testing.T) {
	for _, tc := range []struct {
		id     string
		wireID string
		fields []Field
	}{
		{TypeBearer, "core.bearer/v1", []Field{
			{Name: "token", Secret: true, Required: true, Format: "bearer-token"},
		}},
		{TypeBasic, "core.basic/v1", []Field{
			{Name: "username", Required: true, Format: "text"},
			{Name: "password", Secret: true, Required: true, Format: "text"},
		}},
		{TypeX509, "core.x509/v1", []Field{
			{Name: "certificate_chain", Required: true, Format: "pem-certificate-chain", Multiline: true},
			{Name: "private_key", Secret: true, Required: true, Format: "pem-private-key", Multiline: true},
		}},
		{TypeSSHKey, "core.ssh-key/v1", []Field{
			{Name: "private_key", Secret: true, Required: true, Format: "openssh-private-key", Multiline: true},
		}},
		{TypeSSHCert, "core.ssh-cert/v1", []Field{
			{Name: "certificate", Required: true, Format: "openssh-user-certificate"},
			{Name: "private_key", Secret: true, Required: true, Format: "openssh-private-key", Multiline: true},
		}},
		{TypeOAuthTokenSet, "core.oauth-token-set/v1", []Field{
			{Name: "access_token", Secret: true, Required: true, Format: "oauth-token"},
			{Name: "refresh_token", Secret: true, Format: "oauth-token"},
			{Name: "token_type", Required: true, Format: "oauth-token-type"},
		}},
		{TypeOpaque, "core.opaque/v1", []Field{
			{Name: "value", Secret: true, Required: true, Format: "bytes"},
		}},
	} {
		t.Run(tc.wireID, func(t *testing.T) {
			got, ok := canonicalFields(tc.id)
			if !ok || tc.id != tc.wireID || !reflect.DeepEqual(schemaOf(got), tc.fields) {
				t.Fatal("canonical schema changed")
			}
			got[0] = Field{}
			again, _ := canonicalFields(tc.id)
			if !reflect.DeepEqual(schemaOf(again), tc.fields) {
				t.Fatal("lookup exposed mutable SDK schema")
			}
		})
	}
	for _, id := range []string{"", "core.other/v1", "core.bearer/v2", "registry.robot-basic/v1"} {
		if fields, ok := canonicalFields(id); ok || fields != nil {
			t.Fatal("noncanonical type received a core schema")
		}
	}
}

// Check against a snapshot: shared slices alone cannot detect in-place changes.
func requireMaterialBytes(t *testing.T, input, want []byte, fields ...[]byte) {
	t.Helper()
	if !bytes.Equal(input, want) {
		t.Fatal("input bytes changed")
	}
	for _, field := range fields {
		if !bytes.Equal(field, want) {
			t.Fatal("field bytes differ from the complete input")
		}
		if len(field) == 0 || &field[0] != &input[0] {
			t.Fatal("field does not share the nonempty input slice")
		}
	}
}

func TestSingleFieldMaterial(t *testing.T) {
	for _, tc := range []struct {
		id    string
		field string
		pack  func([]byte) Material
		read  func(Material) ([]byte, error)
	}{
		{TypeBearer, "token", Bearer, ReadBearer},
		{TypeSSHKey, "private_key", SSHKey, ReadSSHKey},
		{TypeOpaque, "value", Opaque, ReadOpaque},
	} {
		t.Run(tc.id, func(t *testing.T) {
			value := []byte("test-only value")
			if tc.id == TypeOpaque {
				value = []byte{0xff, 0, 0xab}
			}
			want := bytes.Clone(value)
			m := tc.pack(value)
			if len(m) != 1 {
				t.Fatal("constructor did not return exactly one field")
			}
			requireMaterialBytes(t, value, want, m[tc.field])
			m["subtype"] = []byte("extension")
			got, err := tc.read(m)
			if err != nil {
				t.Fatal("reader rejected the canonical field")
			}
			requireMaterialBytes(t, value, want, m[tc.field], got)
			for _, invalid := range []Material{nil, {tc.field: {}}, {"other": value}} {
				partial, refusal := tc.read(invalid)
				if partial != nil || !errors.Is(refusal, ErrInvalidMaterial) {
					t.Fatal("missing or empty field did not fail closed")
				}
			}
		})
	}
}

func TestPairedMaterial(t *testing.T) {
	for _, tc := range []struct {
		id            string
		first, second string
		pack          func([]byte, []byte) Material
		read          func(Material) ([]byte, []byte, error)
	}{
		{TypeBasic, "username", "password", Basic, ReadBasic},
		{TypeX509, "certificate_chain", "private_key", X509, ReadX509},
		{TypeSSHCert, "certificate", "private_key", SSHCert, ReadSSHCert},
	} {
		t.Run(tc.id, func(t *testing.T) {
			first, second := []byte("first field"), []byte("second field")
			wantFirst, wantSecond := bytes.Clone(first), bytes.Clone(second)
			m := tc.pack(first, second)
			if len(m) != 2 {
				t.Fatal("constructor did not return exactly two fields")
			}
			requireMaterialBytes(t, first, wantFirst, m[tc.first])
			requireMaterialBytes(t, second, wantSecond, m[tc.second])
			m["subtype"] = []byte("extension")
			a, b, err := tc.read(m)
			if err != nil {
				t.Fatal("reader rejected the canonical pair")
			}
			requireMaterialBytes(t, first, wantFirst, m[tc.first], a)
			requireMaterialBytes(t, second, wantSecond, m[tc.second], b)
			for _, invalid := range []Material{nil, {tc.first: first}, {tc.second: second},
				{tc.first: {}, tc.second: second}, {tc.first: first, tc.second: {}}} {
				partialA, partialB, refusal := tc.read(invalid)
				if partialA != nil || partialB != nil || !errors.Is(refusal, ErrInvalidMaterial) {
					t.Fatal("reader returned a partial pair or unclassified refusal")
				}
			}
		})
	}
}

func TestOAuthMaterial(t *testing.T) {
	access, refresh, kind := []byte("access"), []byte("refresh"), []byte("Bearer")
	for _, optional := range [][]byte{nil, {}, refresh} {
		wantAccess, wantRefresh, wantKind := bytes.Clone(access), bytes.Clone(optional), bytes.Clone(kind)
		m := OAuthTokenSet(access, optional, kind)
		requireMaterialBytes(t, access, wantAccess, m["access_token"])
		requireMaterialBytes(t, kind, wantKind, m["token_type"])
		wantFields := 2
		if len(optional) != 0 {
			wantFields++
			requireMaterialBytes(t, optional, wantRefresh, m["refresh_token"])
		}
		if len(m) != wantFields {
			t.Fatal("constructor returned unexpected OAuth fields")
		}
		a, r, k, err := ReadOAuthTokenSet(m)
		if err != nil || len(m) != wantFields {
			t.Fatal("reader rejected or changed the OAuth material")
		}
		requireMaterialBytes(t, access, wantAccess, m["access_token"], a)
		requireMaterialBytes(t, kind, wantKind, m["token_type"], k)
		if len(optional) == 0 {
			if r != nil {
				t.Fatal("reader did not return nil for an absent refresh token")
			}
		} else {
			requireMaterialBytes(t, optional, wantRefresh, m["refresh_token"], r)
		}
	}
}

func TestOAuthMaterialRefusals(t *testing.T) {
	access, refresh, kind := []byte("access"), []byte("refresh"), []byte("Bearer")
	for _, invalid := range []Material{nil, {"access_token": access}, {"token_type": kind},
		{"access_token": {}, "refresh_token": refresh, "token_type": kind}} {
		a, r, k, err := ReadOAuthTokenSet(invalid)
		if a != nil || r != nil || k != nil || !errors.Is(err, ErrInvalidMaterial) {
			t.Fatal("reader returned a partial OAuth token set or unclassified refusal")
		}
	}
	for _, optional := range [][]byte{nil, {}, refresh} {
		m := OAuthTokenSet(access, optional, kind)
		if b, err := ReadBearer(m); b != nil || !errors.Is(err, ErrInvalidMaterial) {
			t.Fatal("OAuth token set was automatically projected to bearer")
		}
	}
	if v, err := ReadOpaque(Bearer(access)); v != nil || !errors.Is(err, ErrInvalidMaterial) {
		t.Fatal("opaque was treated as a wildcard")
	}
}

func TestMaterialWipe(t *testing.T) {
	// Spare capacity and bytes before the field are not owned by this material.
	buf := []byte{7, 1, 2, 3, 8}
	alias := buf[1:4]
	other := []byte{4, 5}
	m := Material{"first": alias, "overlap": alias[1:], "other": other, "empty": nil}
	aliasMap := m
	distinct := bytes.Clone(alias)
	m.Wipe()
	if len(aliasMap) != 0 || !bytes.Equal(buf, []byte{7, 0, 0, 0, 8}) || !bytes.Equal(other, []byte{0, 0}) {
		t.Fatal("wipe did not clear exactly the visible fields, their aliases, and the map")
	}
	if !bytes.Equal(distinct, []byte{1, 2, 3}) {
		t.Fatal("wipe affected an independent copy")
	}
	m.Wipe()
	Material(nil).Wipe()
}
