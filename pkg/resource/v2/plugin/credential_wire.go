package plugin

import (
	"bytes"
	"iter"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// admitFrameSize is also called on the scatter/gather gRPC buffer, before it
// is joined into a contiguous allocation. Never retain an oversized import.
func admitFrameSize(size int, d protoreflect.MessageDescriptor) error {
	if size > cw.MaxFrameBytes && d.ParentFile().Package() == cw.Namespace {
		return limited("credential frame exceeds byte limit")
	}
	if size > MaxWireBytes {
		return limited("resource message exceeds byte limit")
	}
	return nil
}

type credentialState struct {
	shape  credentialShape
	counts [wirePresenceBits]uint8
	// Borrow opaque handles only for the duration of admission of this one list.
	handles                                      [][]byte
	slotRequired, slotNamed, accessFailure       bool
	needsRevoke, needsObserve, revokes, observes bool
	// A Field which is secret or multiline, and one which has a default value, for the rule that the
	// two do not meet. The choices are counted with every other list.
	hidden, defaulted bool
}

func (b *wireBudget) credentialMessage(data []byte, d protoreflect.MessageDescriptor, depth int) error {
	// Only the descriptor's three well-known leaf messages share this walk.
	if d.ParentFile().Package() != cw.Namespace {
		return b.credentialWellKnown(data, d, depth)
	}
	policy, ok := credentialShapes[d.Name()]
	if !ok || len(policy.fields) != d.Fields().Len() {
		return unsupported("missing credential descriptor policy")
	}
	c := credentialState{shape: policy}
	s := wireMessage{descriptor: d, credential: &c}
	if err := b.walkFields(data, &s, depth); err != nil {
		return err
	}
	if d.Name() == "ImportDrafts" {
		return credentialDraftBindings(data, s.keys)
	}
	return nil
}

func (c *credentialState) field(f protoreflect.FieldDescriptor) error {
	i := f.Index() // The shared walker has already bounded this index.
	rule := c.shape.fields[i]
	if f.Name() != rule.name || (f.IsList() || f.IsMap()) != (rule.maxItems != 0) {
		return unsupported("unreviewed credential protobuf field")
	}
	if rule.maxItems != 0 {
		if int(c.counts[i]) >= rule.maxItems {
			return limited("credential collection exceeds entry limit")
		}
		c.counts[i]++
	}
	return nil
}

func (c *credentialState) varint(f protoreflect.FieldDescriptor, v uint64) error {
	switch f.Name() {
	case "version":
		if v != uint64(contract.CredentialWire) {
			return unsupported("unsupported credential wire version")
		}
	case "secret", "multiline":
		c.hidden = c.hidden || v == 1
	case "order":
		if v > cw.MaxFieldOrder {
			return limited("credential field order exceeds limit")
		}
	case "broker_id", "revision", "binding_revision", "channel_authenticated":
		if v == 0 {
			return invalid("zero credential binding, revision or authentication indication")
		}
	case "revokes":
		c.revokes = v == 1
	case "observes":
		c.observes = v == 1
	}
	return nil
}

func (c *credentialState) bytes(f protoreflect.FieldDescriptor, v []byte, keys *map[wireKey]struct{}) error {
	rule := c.shape.fields[f.Index()]
	// An explicitly encoded proto3 scalar default is equivalent to omission
	// only for optional scalars without presence, never for reserved fields.
	if len(v) == 0 && !rule.required && rule.maxItems == 0 && !f.HasPresence() {
		return nil
	}
	if check := rule.check; check != nil {
		if err := check(v); err != nil {
			return err
		}
	}
	if f.Name() == "default_value" {
		c.defaulted = true
	}
	switch f.Name() {
	case "code":
		c.accessFailure = string(v) == cw.AccessRequired
		c.slotRequired = string(v) == cw.CredentialRequired
	case "slot":
		c.slotNamed = len(v) != 0
	case "revocation_class":
		c.needsObserve = string(v) == cw.Verified
		c.needsRevoke = c.needsObserve || string(v) == cw.Explicit
	}
	if !f.IsList() {
		return nil
	}
	switch f.Kind() { //nolint:exhaustive // Message collections are keyed only after their children pass admission.
	case protoreflect.StringKind:
		if duplicateWireKey(keys, f.Number(), string(v)) {
			return invalid("duplicate credential set member")
		}
	case protoreflect.BytesKind: // Only Envelope.parent_leases is a repeated bytes field in v1.
		return c.uniqueHandle(v)
	}
	return nil
}

// Each use concerns one bounded list (at most 32 entries), so compare borrowed
// spans directly instead of copying secret source or lease handles into map keys.
func (c *credentialState) uniqueHandle(v []byte) error {
	for _, seen := range c.handles {
		if bytes.Equal(v, seen) {
			return invalid("duplicate credential reference")
		}
	}
	c.handles = append(c.handles, v)
	return nil
}

// child runs after structural and semantic admission of the entire child. All
// keyed v1 collections put the key in tag 1. Claims use both kind and value;
// connection drafts have no unique key (one import can propose many for one plugin).
func (c *credentialState) child(f protoreflect.FieldDescriptor, v []byte, keys *map[wireKey]struct{}) error {
	if !f.IsList() && !f.IsMap() {
		return nil
	}
	var key string
	switch f.Message().Name() {
	case "ConnectionDraft":
		return nil
	case "Source":
		slot, ref := credentialPair(v)
		if err := c.uniqueHandle(ref); err != nil {
			return err
		}
		key = string(slot)
	case "Claim":
		key = credentialClaimKey(v)
	default:
		key = rawEntryKey(v)
	}
	if duplicateWireKey(keys, f.Number(), key) {
		return invalid("duplicate credential collection key")
	}
	return nil
}

// credentialPair borrows fields 1 and 2 of an already admitted message with
// exactly two required length-delimited fields. Wire order is insignificant.
func credentialPair(data []byte) ([]byte, []byte) {
	number, _, tag := protowire.ConsumeTag(data)
	first, size := protowire.ConsumeBytes(data[tag:])
	data = data[tag+size:]
	_, _, tag = protowire.ConsumeTag(data)
	second, _ := protowire.ConsumeBytes(data[tag:])
	if number == 1 {
		return first, second
	}
	return second, first
}

func credentialClaimKey(data []byte) string {
	// Exactly two distinct, printable strings were admitted. NUL cannot occur
	// in either string and field order on the wire has no significance.
	kind, value := credentialPair(data)
	return string(kind) + "\x00" + string(value)
}

// Only run on an entirely admitted ImportDrafts. Definitions can follow uses.
// Walk the bounded result again without decoding/copying protected material or
// retaining a second set of referenced keys; skip all credential bodies.
func credentialDraftBindings(result []byte, keys map[wireKey]struct{}) error {
	const (
		credentialsField = 2 // ImportDrafts.credentials, keyed by local_key in child.
		connectionsField = 3 // ImportDrafts.connections.
		slotsField       = 4 // ConnectionDraft.slot_draft_keys.
	)
	for connection := range admittedBlobs(result, connectionsField) {
		for entry := range admittedBlobs(connection, slotsField) {
			_, key := credentialPair(entry)
			if _, ok := keys[wireKey{field: credentialsField, key: string(key)}]; !ok {
				return invalid("connection binding names no credential draft in this import")
			}
		}
	}
	return nil
}

// admittedBlobs iterates one repeated length-delimited tag after the shared
// walker has already checked all tags, wire types and lengths.
func admittedBlobs(message []byte, want protowire.Number) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for data := message; len(data) != 0; {
			n, t, tag := protowire.ConsumeTag(data)
			data = data[tag:]
			if n == want {
				v, size := protowire.ConsumeBytes(data)
				if !yield(v) {
					return
				}
				data = data[size:]
			} else {
				data = data[protowire.ConsumeFieldValue(n, t, data):]
			}
		}
	}
}

func (c *credentialState) finish(s *wireMessage) error {
	if s.seen&c.shape.required != c.shape.required {
		return invalid("missing required credential field")
	}
	switch s.descriptor.Name() {
	case "Expiry", "IssueResult", "PromptRequest":
		if s.selections == 0 {
			return invalid("missing credential oneof selection")
		}
	case "Inventory":
		if s.seen == 1 { // Only version: no type, issuer or slot was declared.
			return invalid("empty credential declaration inventory")
		}
	case "Issuer":
		if c.needsRevoke && !c.revokes || c.needsObserve && !c.observes {
			return invalid("issuer revocation class lacks its declared operations")
		}
	case "Field":
		// A default or choices need a form control which shows them; a secret or multiline one has none.
		choices := s.descriptor.Fields().ByName("choices")
		if c.hidden && (c.defaulted || c.counts[choices.Index()] != 0) {
			return invalid("secret or multiline credential field with a default or choices")
		}
	case "CredentialFailure":
		if c.slotRequired && !c.slotNamed {
			return invalid("missing slot for credential-required failure")
		}
		field := s.descriptor.Fields().ByName("suggested_issuer")
		if !c.accessFailure && s.seen&(uint64(1)<<field.Index()) != 0 {
			return invalid("issuer suggestion requires an access failure")
		}
	}
	return nil
}

func reservedCredentialField([]byte) error {
	return unsupported("credential envelope field is not negotiated in v1")
}

func credentialDelivery(v []byte) error {
	if len(v) > cw.MaxIDBytes {
		return limited("credential delivery mode exceeds limit")
	}
	if cw.ValidDelivery(string(v)) {
		return nil
	}
	switch string(v) {
	case "injected", "identity":
		return unsupported("reserved credential delivery mode")
	default:
		return unsupported("unknown credential delivery mode")
	}
}

func credentialBytes(maxSize int, allowEmpty bool) credentialCheck {
	return func(v []byte) error {
		if len(v) > maxSize {
			return limited("credential bytes exceed field limit")
		}
		if !allowEmpty && len(v) == 0 {
			return invalid("empty credential byte field")
		}
		return nil
	}
}

// Match native connection metadata: an ID is nonempty, bounded UTF-8, not
// display text. A reference must preserve the host's ID byte for byte.
func credentialConnectionID(id []byte) error {
	if len(id) > cw.MaxConnectionIDBytes {
		return limited("credential connection ID exceeds byte limit")
	}
	if len(id) == 0 || !utf8.Valid(id) {
		return invalid("invalid credential connection ID")
	}
	return nil
}

func credentialText(maxSize int, valid func(string) bool) credentialCheck {
	return func(v []byte) error {
		if len(v) > maxSize {
			return limited("credential text exceeds field limit")
		}
		if !cw.ValidText(string(v)) || valid != nil && !valid(string(v)) {
			return invalid("invalid credential text field")
		}
		return nil
	}
}

func credentialChoices(values ...string) credentialCheck {
	return credentialText(cw.MaxIDBytes, func(value string) bool { return slices.Contains(values, value) })
}

// credentialText rejects controls anywhere. Also refuse padding outright:
// a URL consumer may strip it and expose userinfo that admission did not see.
func credentialURL(valid func(string) bool) credentialCheck {
	return credentialText(cw.MaxURLBytes, func(value string) bool {
		return strings.TrimSpace(value) == value && valid(value)
	})
}

// Syntax only. The host must still authorize the intended origin and bind any
// loopback response to this operation; neither follows from a well-formed URL.
func credentialHTTPS(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

// Native endpoints need not be HTTPS or even URIs. When a URI authority is
// present, userinfo (including a username alone) must not enter public metadata.
func credentialEndpoint(value string) bool {
	// Isolate the authority first: an invalid port or an unrelated malformed
	// escape in a path must not let visible userinfo through as a native label.
	prefix, authority, found := strings.Cut(value, "//")
	if !found {
		return true
	}
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		authority = authority[:end]
	}
	if !strings.Contains(authority, "@") {
		return true
	}
	if prefix == "" { // Scheme-relative URI.
		return false
	}
	u, err := url.Parse(prefix)
	return err != nil || u.Scheme == "" || len(prefix) != len(u.Scheme)+1
}

func (b *wireBudget) credentialWellKnown(data []byte, d protoreflect.MessageDescriptor, depth int) error {
	if d.ParentFile().Package() != "google.protobuf" {
		return unsupported("unknown credential child package")
	}
	// Reuse the shared walk's canonical scalar, timestamp and duration checks.
	s := wireMessage{descriptor: d}
	switch d.Name() {
	case "Empty", "Timestamp":
		return b.walkFields(data, &s, depth)
	case "Duration":
		if err := b.walkFields(data, &s, depth); err != nil {
			return err
		}
		if s.durationSeconds < 0 || s.durationSeconds == 0 && s.durationNanos <= 0 {
			return invalid("credential duration must be positive")
		}
		return nil
	default:
		return unsupported("unknown credential child message")
	}
}
