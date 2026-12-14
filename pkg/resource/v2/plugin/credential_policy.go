package plugin

import (
	"google.golang.org/protobuf/reflect/protoreflect"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

type credentialCheck func([]byte) error

type credentialField struct {
	name     protoreflect.Name
	check    credentialCheck
	maxItems int
	required bool
}

func necessary(name protoreflect.Name, check credentialCheck) credentialField {
	return credentialField{name: name, check: check, required: true}
}

func optional(name protoreflect.Name, check credentialCheck) credentialField {
	return credentialField{name: name, check: check}
}

func (f credentialField) list(maxItems int) credentialField {
	f.maxItems = maxItems
	return f
}

type credentialShape struct {
	fields   []credentialField
	required uint64
}

// shape indexes rules in descriptor order. field checks each name before use;
// a descriptor addition or reorder cannot silently inherit another field's rule.
func shape(fields ...credentialField) credentialShape {
	s := credentialShape{fields: fields}
	for i, field := range fields {
		if field.required {
			s.required |= uint64(1) << i
		}
	}
	return s
}

// Each credential field is deliberately admitted or refused. No default rule
// admits a future descriptor. WKT children share the strict timestamp/duration checks.
//
// A row is also half of the rule for extending the wire. A field added after the
// first release takes a row here, because this table admits no field it does not
// list, and a feature in pkg/credential/protocol, which the peers must negotiate:
// a sender includes the field only for a peer that did, and a receiver refuses it
// from one that did not. This table admits bytes and cannot know a negotiation, so
// the receivers in pkg/credential make that refusal before native dispatch. A row
// fixes a field's shape and its list limit only; what the values may be (a
// parameter's value, a claim's kind and spelling) the same receivers check.
//
//nolint:gochecknoglobals // Immutable descriptor policy, built once rather than per frame.
var credentialShapes = credentialContracts()

func credentialContracts() map[protoreflect.Name]credentialShape {
	version := necessary("version", nil)
	id := credentialText(cw.MaxIDBytes, nil)
	label := credentialText(cw.MaxLabelBytes, nil)
	typeID := credentialText(cw.MaxTypeIDBytes, cw.ValidTypeID)
	slot := credentialText(cw.MaxIDBytes, cw.ValidSlot)
	issuer := credentialText(cw.MaxIDBytes, cw.ValidIssuer)
	name := credentialText(cw.MaxIDBytes, cw.ValidFieldName)
	handle := credentialBytes(cw.MaxHandleBytes, false)
	opID := necessary("operation_id", id)
	issuerID := necessary("issuer_id", issuer)
	leaseHandle := necessary("lease_handle", handle)
	revision := necessary("revision", nil)
	ttl := optional("max_ttl", nil)
	pending := optional("pending_handle", credentialBytes(cw.MaxPendingBytes, false))
	privateState := optional("issuer_private_state", credentialBytes(cw.MaxPrivateStateBytes, false))
	revocationHandle := optional("revocation_handle", credentialBytes(cw.MaxRevocationHandleBytes, false))
	answer := optional("protected_prompt_answer", credentialBytes(cw.MaxPromptAnswerBytes, false))
	inputs := optional("inputs", nil).list(cw.MaxParentLeases)
	material := necessary("material", nil)
	metadata := necessary("metadata", nil)
	revocation := necessary("revocation_class", credentialText(cw.MaxIDBytes, cw.ValidRevocation))
	sourceRef := necessary("source_ref", handle)
	silent := optional("silent", nil)
	expiry := necessary("expiry", nil)
	renewAfter := optional("renew_after", nil)
	renewable := optional("renewable", nil)
	plugin := necessary("plugin", credentialText(cw.MaxPluginIDBytes, cw.ValidPluginID))
	heading := necessary("type_id", typeID)
	kinds := credentialText(cw.MaxIDBytes, cw.ValidPromptKind)
	features := optional("features", credentialText(cw.MaxIDBytes, cw.ValidFeature)).list(cw.MaxFeatures)
	// Presentation text is plain text for a person: what a member may hold, beyond its limit, is the
	// same for all of them (cw.ValidPresentation). Whether a peer may send any is a negotiation, which
	// the receivers in pkg/credential check; this table admits the shape.
	short := credentialText(cw.MaxTitleBytes, cw.ValidPresentation)
	long := credentialText(cw.MaxHelpBytes, cw.ValidPresentation)
	title, description := optional("title", short), optional("description", long)
	category := optional("category", credentialText(cw.MaxIDBytes, cw.ValidCategory))
	icon := optional("icon", credentialText(cw.MaxIconBytes, cw.ValidIconID))
	groupName := credentialText(cw.MaxGroupBytes, cw.ValidGroupName)
	contracts := map[protoreflect.Name]credentialShape{
		"Version":     shape(version),
		"Features":    shape(version, features),
		"BindRequest": shape(version, necessary("broker_id", nil), necessary("channel_authenticated", nil)),
		"Slot":        shape(necessary("name", slot), necessary("accepts", typeID).list(cw.MaxTypes), title, description),
		"Field": shape(necessary("name", name), optional("secret", nil), optional("required", nil),
			optional("format", id), optional("multiline", nil),
			optional("label", short), optional("help", long),
			optional("placeholder", credentialText(cw.MaxPlaceholderBytes, cw.ValidPresentation)),
			optional("group", groupName),
			optional("default_value", credentialText(cw.MaxDefaultBytes, cw.ValidPresentation)),
			optional("order", nil), optional("choices", nil).list(cw.MaxChoices)),
		"Choice": shape(necessary("value", credentialText(cw.MaxChoiceValueBytes, cw.ValidPresentation)),
			necessary("label", short)),
		"FieldGroup": shape(necessary("name", groupName), necessary("title", short), optional("collapsed", nil)),
		"Type": shape(necessary("id", credentialText(cw.MaxTypeIDBytes, cw.ValidDeclaredTypeID)),
			optional("extends", typeID), optional("fields", nil).list(cw.MaxMaterialFields),
			optional("imports", nil), optional("describes", nil), title, description, category, icon,
			optional("groups", nil).list(cw.MaxGroups)),
		"Issuer": shape(necessary("id", issuer), necessary("produces", typeID),
			optional("requires", nil).list(cw.MaxParentLeases), revocation,
			optional("interaction_kinds", kinds).list(cw.MaxPromptKinds),
			optional("renews", nil), optional("revokes", nil), optional("observes", nil),
			optional("parameters", nil).list(cw.MaxParameters), title, description, category, icon,
			optional("signs_in", nil)),
		"Inventory": shape(version, optional("types", nil).list(cw.MaxTypes), optional("issuers", nil).list(cw.MaxIssuers),
			optional("slots", nil).list(cw.MaxSlots)),
		"Claim":         shape(necessary("kind", id), necessary("value", credentialText(cw.MaxClaimBytes, nil))),
		"PrivilegeTier": shape(necessary("scale", id), optional("ordinal", nil)),
		"Metadata": shape(heading, necessary("identity_label", label), optional("privilege_tier", nil),
			optional("provenance", label), optional("target_claims", nil).list(cw.MaxClaims)),
		"Material":           shape(optional("fields", nil).list(cw.MaxMaterialFields)),
		"FieldsEntry":        shape(necessary("key", name), necessary("value", credentialBytes(cw.MaxMaterialBytes, true))),
		"TypedMaterial":      shape(version, heading, material),
		"Description":        shape(version, metadata),
		"ImportRequest":      shape(version, heading, necessary("document", credentialBytes(cw.MaxImportBytes, false))),
		"CredentialDraft":    shape(necessary("local_key", id), metadata, material),
		"ConnectionDraft":    connectionDraftShape(plugin, label),
		"SlotDraftKeysEntry": shape(necessary("key", slot), necessary("value", id)),
		"ImportDrafts": shape(version, optional("credentials", nil).list(cw.MaxImportDrafts),
			optional("connections", nil).list(cw.MaxImportDrafts)),
		"DiscoveryRequest": shape(version, issuerID),
		"Candidate":        shape(necessary("issuer_key", id), metadata),
		"Candidates":       shape(version, optional("candidates", nil).list(cw.MaxCandidates)),
		"Source":           shape(necessary("slot", slot), sourceRef),
		"SourceSet": shape(version, necessary("connection_id", credentialConnectionID),
			necessary("binding_revision", nil), optional("slots", nil).list(cw.MaxSources)),
		"SourceRequest": shape(version, sourceRef, optional("target", nil).list(cw.MaxClaims)),
		"Rejection": shape(version, sourceRef, leaseHandle, revision,
			necessary("reason", credentialChoices("target-rejected"))),
		"IssueRequest": shape(version, issuerID, necessary("candidate_key", id), opID, inputs, silent, pending,
			optional("target", nil).list(cw.MaxClaims), ttl, answer, optional("parameters", nil)),
		"Expiry": shape(optional("expires_at", nil), optional("unknown_until_rejected", nil),
			optional("static_expiry", nil)),
		"Issued": shape(material, expiry, renewAfter, renewable, privateState, ttl,
			optional("target", nil).list(cw.MaxClaims), revocationHandle, optional("unrevocable", nil)),
		"Pending": shape(necessary("handle", credentialBytes(cw.MaxPendingBytes, false)),
			necessary("retry_after", nil)),
		"IssueResult": shape(version, optional("issued", nil), optional("pending", nil)),
		"LeaseOperation": shape(version, issuerID, leaseHandle, revision, privateState,
			opID, silent, pending, inputs, ttl, answer, revocationHandle),
		"Observation": shape(version,
			necessary("outcome", credentialChoices(cw.Active, cw.Revoked, cw.Unknown, cw.Unavailable)),
			necessary("observed_at", nil)),
		"IssuerRef":     shape(plugin, necessary("issuer", issuer)),
		"Principal":     shape(necessary("kind", id), necessary("id", id)),
		"HolderBinding": shape(necessary("method", id), necessary("public_key_thumbprint", handle)),
		"Envelope": shape(heading, necessary("issuer", nil), leaseHandle, revision, expiry, renewAfter, renewable, ttl,
			revocation, optional("parent_leases", handle).list(cw.MaxParentLeases),
			optional("grant_id", reservedCredentialField),
			optional("principal_chain", reservedCredentialField).list(cw.MaxPrincipalChain),
			optional("tenant", reservedCredentialField),
			necessary("delivery_mode", credentialDelivery),
			optional("scope", reservedCredentialField).list(cw.MaxScopeEntries),
			optional("holder_binding", reservedCredentialField)),
		"LeaseReply": shape(version, necessary("envelope", nil), material),
		"Replacement": shape(version, revision, necessary("status", credentialChoices("UNBOUND", "ISSUING", "ACTIVE",
			"NEEDS_INTERACTION", "PENDING_APPROVAL", "REFRESHING", "EXPIRED", "REVOKING", "REVOKED", "REVOKE_UNVERIFIED"))),
		"CredentialFailure": shape(necessary("code", credentialText(cw.MaxIDBytes, cw.ValidFailureCode)),
			optional("slot", slot), optional("suggested_issuer", nil)),
	}
	addPromptContracts(contracts, version, opID, id)
	return contracts
}

func connectionDraftShape(plugin credentialField, label credentialCheck) credentialShape {
	return shape(plugin, necessary("label", label),
		optional("endpoint", credentialURL(credentialEndpoint)),
		optional("slot_draft_keys", nil).list(cw.MaxSlots))
}

func addPromptContracts(
	contracts map[protoreflect.Name]credentialShape, version, opID credentialField, id credentialCheck,
) {
	httpsURL := credentialURL(credentialHTTPS)
	contracts["DeviceCode"] = shape(necessary("verification_uri", httpsURL), necessary("user_code", id),
		optional("verification_uri_complete", httpsURL))
	contracts["OpenURL"] = shape(necessary("authorization_uri", httpsURL), necessary("loopback_session", id))
	contracts["Form"] = shape(necessary("fields", nil).list(cw.MaxMaterialFields))
	contracts["ApprovalPending"] = shape()
	contracts["PromptRequest"] = shape(version, opID, optional("device_code", nil), optional("open_url", nil),
		optional("form_mfa", nil), optional("approval_pending", nil))
	disposition := credentialChoices("presented", "denied", "cancelled")
	contracts["PromptReply"] = shape(version, necessary("disposition", disposition))
}
