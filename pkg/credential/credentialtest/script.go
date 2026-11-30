package credentialtest

import (
	"fmt"
	"math"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// scriptIssuer is the provenance of a scripted lease which names none.
func scriptIssuer() credential.IssuerRef {
	return credential.IssuerRef{Plugin: "credentialtest", Issuer: "script"}
}

// A script failure names the lease by position and the broken rule by a fixed
// phrase. It never carries the material, handles or any other author text.
func scriptError(cause error, where, reason string) error {
	return fmt.Errorf("%w: %s: %s", cause, where, reason)
}

const fieldPrivateKey = "private_key"

// coreSchema returns the canonical v1 material schemas, which the SDK treats as
// closed. The SDK checks every delivery against its own copy; this one lets a
// script fail when it is written, not later as an opaque delivery refusal.
func coreSchema(typ string) ([]credential.Field, bool) {
	required := func(names ...string) []credential.Field {
		fields := make([]credential.Field, len(names))
		for i, name := range names {
			fields[i] = credential.Field{Name: name, Required: true}
		}
		return fields
	}
	switch typ {
	case credential.TypeBearer:
		return required("token"), true
	case credential.TypeBasic:
		return required("username", "password"), true
	case credential.TypeX509:
		return required("certificate_chain", fieldPrivateKey), true
	case credential.TypeSSHKey:
		return required(fieldPrivateKey), true
	case credential.TypeSSHCert:
		return required("certificate", fieldPrivateKey), true
	case credential.TypeOAuthTokenSet:
		return append(required("access_token", "token_type"), credential.Field{Name: "refresh_token"}), true
	case credential.TypeOpaque:
		return required("value"), true
	default:
		return nil, false
	}
}

// schemaFields returns every field a type declares, inherited ones included.
// A type that is neither canonical nor declared (or whose base is not) has no
// local schema: the SDK then leaves its validation to the delivery check.
func (h *Harness) schemaFields(typ string) ([]credential.Field, bool) {
	var fields []credential.Field
	for range 8 { // A declared chain is short; the SDK rejects cycles.
		if base, ok := coreSchema(typ); ok {
			return append(base, fields...), true
		}
		i := slices.IndexFunc(h.inventory.Types, func(d credential.TypeDeclaration) bool { return d.ID == typ })
		if i < 0 {
			return nil, false
		}
		fields = append(slices.Clone(h.inventory.Types[i].Fields), fields...)
		if typ = h.inventory.Types[i].Extends; typ == "" {
			return fields, true
		}
	}
	return nil, false
}

// materialReason reports the first rule the material breaks, as a fixed phrase.
func (h *Harness) materialReason(typ string, m credential.Material) string {
	if len(m) == 0 {
		return "material is missing"
	}
	if len(m) > cw.MaxMaterialFields {
		return "material has too many fields"
	}
	encoded := 0
	for name, value := range m {
		if len(value) > cw.MaxMaterialBytes {
			return "a material field exceeds the SDK size limit"
		}
		const keyTag, valueTag = 1, 2
		entry := protowire.SizeTag(keyTag) + protowire.SizeBytes(len(name))
		entry += protowire.SizeTag(valueTag) + protowire.SizeBytes(len(value))
		encoded += protowire.SizeTag(1) + protowire.SizeBytes(entry)
	}
	if encoded > cw.MaxFrameBytes {
		return "material exceeds the SDK frame limit"
	}
	fields, known := h.schemaFields(typ)
	if !known {
		return ""
	}
	for _, f := range fields {
		if f.Required && len(m[f.Name]) == 0 {
			return "a required material field is missing"
		}
	}
	for name := range m {
		if !slices.ContainsFunc(fields, func(f credential.Field) bool { return f.Name == name }) {
			return "material has a field its type does not declare"
		}
	}
	return ""
}

// checkScript applies the rules a bound or issuer-input lease must satisfy to
// be delivered. An immediate lease reaches an issuer within this attempt, so
// its time rules are judged now. A bound lease is judged when it is delivered:
// binding one that is already expired is a legitimate way to test expiry.
func (h *Harness) checkScript(
	where string, accepts []string, l credential.Lease, immediate bool, now time.Time,
) error {
	if !slices.Contains(accepts, l.Type) {
		return scriptError(credential.ErrInvalidMaterial, where, "the slot does not accept the lease type")
	}
	if reason := h.materialReason(l.Type, l.Material); reason != "" {
		return scriptError(credential.ErrInvalidMaterial, where, reason)
	}
	at, finite := l.Expiry.ExpiresAt()
	switch {
	case !finite && !l.Expiry.IsStatic() && !l.Expiry.IsUnknownUntilRejected():
		return scriptError(errScript, where, "expiry is required (Until, Static or UnknownUntilRejected)")
	case l.MaxTTL < 0 || l.MaxTTL != 0 && !finite:
		return scriptError(credential.ErrInvalidMaterial, where, "a maximum lifetime needs a finite expiry")
	case len(l.Handle) > cw.MaxHandleBytes || len(l.ParentLeases) > cw.MaxParentLeases:
		return scriptError(errScript, where, "handle or parent list exceeds the SDK limits")
	}
	for _, parent := range l.ParentLeases {
		if len(parent) == 0 || len(parent) > cw.MaxHandleBytes || len(l.Handle) != 0 && string(parent) == string(l.Handle) {
			return scriptError(errScript, where, "a parent handle is empty, too long or the lease itself")
		}
	}
	if immediate {
		switch {
		case finite && !at.After(now):
			return scriptError(credential.ErrLeaseExpired, where, "the input has expired")
		case l.MaxTTL != 0 && at.After(now.Add(l.MaxTTL)):
			return scriptError(credential.ErrInvalidMaterial, where, "the lease outlives its maximum lifetime")
		}
		return nil
	}
	if h.withdrawn(l) {
		return scriptError(errScript, where, "a handle was withdrawn earlier in this test; use a new handle")
	}
	return nil
}

// withdrawn reports whether the lease or any parent names an already denied handle.
func (h *Harness) withdrawn(l credential.Lease) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.blocked(l)
}

// maxRevision is reserved for a terminal withdrawal notification.
const maxRevision = math.MaxUint64
