package action

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
)

// DescriptorDigest returns the lowercase hex SHA-256 of an admitted
// descriptor's compact JSON. Map order and input whitespace do not affect it;
// explicit optional values remain part of the pin.
func DescriptorDigest(d Descriptor) (string, error) {
	if err := Validate(d); err != nil {
		return "", err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return "", errors.New("invalid action descriptor JSON")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// UnmarshalJSON admits a descriptor with exact, case-sensitive member names.
// It rejects duplicate, null, and unknown members at every descriptor level,
// and applies the same rules as Validate without changing d on failure.
func (d *Descriptor) UnmarshalJSON(data []byte) error {
	// A schema owns its raw depth budget and may be one level below this root.
	fields, err := strictJSONObject(data, jsonLimits{bytes: maxDescriptorBytes, depth: toolJSONDepth + 1, nodes: maxDescriptorNodes})
	if err != nil {
		return err
	}
	if err = checkActionMembers(fields, "id", "label", "description", "keywords", "icon", "scope", "streaming", "effect",
		"paramsSchema", "outputSchema", "hidden", "group", "order", "confirmation", "availability", "cancellation",
		"deadlineSeconds", "progressSchema", "idempotent", "openWorld", "keybinding", "presentation", "bulk", "preview",
		"follows", "minIntervalMs", "connectionOwner", "formState",
		"reversedBy", "accepts"); err != nil {
		return err
	}
	if raw := fields["keywords"]; raw != nil {
		if err = checkKeywordsJSON(raw); err != nil {
			return err
		}
	}
	for _, key := range [...]string{"id", "scope", "streaming", "effect"} {
		if _, present := fields[key]; !present {
			return errors.New("missing required action descriptor field: " + key)
		}
	}
	if raw := fields["confirmation"]; raw != nil {
		if _, err := actionMetadataObject(raw, "title", "message", "label"); err != nil {
			return err
		}
	}
	if raw := fields["presentation"]; raw != nil {
		if _, err = actionMetadataObject(raw, "primary", "palette", "agent", "agentOnly"); err != nil {
			return err
		}
	}
	if raw := fields["follows"]; raw != nil {
		if _, err = actionMetadataObject(raw, "self", "types", "where", "dimension"); err != nil {
			return err
		}
	}
	if raw := fields["accepts"]; raw != nil {
		if _, err = actionMetadataObject(raw, "types", "selection"); err != nil {
			return err
		}
	}
	if raw := fields["availability"]; raw != nil {
		if err := checkAvailabilityJSON(raw); err != nil {
			return err
		}
	}

	// Syntax, exact member names and nulls have been checked for the envelope.
	// Nested schemas and tagged scalars run their own typed admission checks.
	type plain Descriptor
	var out plain
	if err := json.Unmarshal(data, &out); err != nil {
		if errors.Is(err, ErrLimit) {
			return err
		}
		return errors.New("invalid action descriptor JSON value")
	}
	candidate := Descriptor(out)
	if err := Validate(candidate); err != nil {
		return err
	}
	*d = candidate
	return nil
}

func checkActionMembers(fields map[string]json.RawMessage, allowed ...string) error {
	for name, raw := range fields {
		if !slices.Contains(allowed, name) {
			return errors.New("unknown action JSON field")
		}
		if nullActionJSON(raw) {
			return errors.New("action JSON field must not be null")
		}
	}
	return nil
}

func nullActionJSON(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// The outer strict scan already rejected duplicates and malformed Unicode.
func actionMetadataObject(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("action metadata must be a JSON object")
	}
	return fields, checkActionMembers(fields, allowed...)
}

func checkAvailabilityJSON(raw json.RawMessage) error {
	fields, err := actionMetadataObject(raw, "representation", "when", "reason", "provider")
	if err != nil {
		return err
	}
	provider := fields["provider"]
	if provider != nil {
		if _, err = actionMetadataObject(provider, "operations"); err != nil {
			return err
		}
	}
	when, hasWhen := fields["when"]
	if !hasWhen && provider != nil {
		return nil
	}
	var conditions []json.RawMessage
	err = json.Unmarshal(when, &conditions)
	if err != nil || len(conditions) == 0 || len(conditions) > maxAvailabilityConditions {
		return errors.New("action availability requires one to eight JSON conditions")
	}
	for _, condition := range conditions {
		if _, err := actionMetadataObject(condition, "field", "op", "value"); err != nil {
			return err
		}
	}
	return nil
}
