package plugin_test

import (
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

// What the byte-level policy admits for the presentation a plugin may declare once
// credential.presentation.v1 is negotiated: the shape of each member, its limit and its text. Whether a peer
// may send any at all is a negotiation, answered above the codec. The numbers below are literal on purpose:
// a change to a constant must not silently move the positive and negative cases.
func TestCredentialPresentationLimits(t *testing.T) {
	c := newCredentialCases(t)
	region := cat(text(1, "region"), text(4, "text")) // A plain field, which may carry a default or choices.
	for _, tc := range []struct {
		name, message string
		tag           protowire.Number
		base          []byte
		limit         int
	}{
		{"field label", "Field", 6, region, 64},
		{"field help", "Field", 7, region, 256},
		{"field placeholder", "Field", 8, region, 128},
		{"field group", "Field", 9, region, 64},
		{"field default", "Field", 10, region, 256},
		{"type title", "Type", 6, c.frames["Type"], 64},
		{"type description", "Type", 7, c.frames["Type"], 256},
		{"type icon", "Type", 9, c.frames["Type"], 32},
		{"issuer title", "Issuer", 10, c.frames["Issuer"], 64},
		{"issuer description", "Issuer", 11, c.frames["Issuer"], 256},
		{"issuer icon", "Issuer", 13, c.frames["Issuer"], 32},
		{"slot title", "Slot", 3, c.frames["Slot"], 64},
		{"slot description", "Slot", 4, c.frames["Slot"], 256},
		{"choice value", "Choice", 1, c.frames["Choice"], 128},
		{"choice label", "Choice", 2, c.frames["Choice"], 64},
		{"group name", "FieldGroup", 1, c.frames["FieldGroup"], 64},
		{"group title", "FieldGroup", 2, c.frames["FieldGroup"], 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := strings.Repeat("x", tc.limit)
			c.check(t, tc.message, replace(tc.base, tc.tag, text(tc.tag, value)), true)
			c.check(t, tc.message, replace(tc.base, tc.tag, text(tc.tag, value+"x")), false)
		})
	}
}

func TestCredentialPresentationText(t *testing.T) {
	c := newCredentialCases(t)
	region := cat(text(1, "region"), text(4, "text"))
	// Every member of presentation text takes the same plain text: one line of printable UTF-8, with no leading
	// or trailing space and no angle bracket.
	members := []struct {
		name, message string
		tag           protowire.Number
		base          []byte
	}{
		{"field label", "Field", 6, region}, {"field help", "Field", 7, region},
		{"field placeholder", "Field", 8, region}, {"field default", "Field", 10, region},
		{"type title", "Type", 6, c.frames["Type"]}, {"type description", "Type", 7, c.frames["Type"]},
		{"issuer title", "Issuer", 10, c.frames["Issuer"]}, {"issuer description", "Issuer", 11, c.frames["Issuer"]},
		{"slot title", "Slot", 3, c.frames["Slot"]}, {"slot description", "Slot", 4, c.frames["Slot"]},
		{"choice value", "Choice", 1, c.frames["Choice"]}, {"choice label", "Choice", 2, c.frames["Choice"]},
		{"group title", "FieldGroup", 2, c.frames["FieldGroup"]},
	}
	for _, member := range members {
		t.Run(member.name, func(t *testing.T) {
			for _, ok := range []string{"Access key ID", "a", "ssh-ed25519-cert-v01@openssh.com AAAA...", "résumé", "a  b"} {
				c.check(t, member.message, replace(member.base, member.tag, text(member.tag, ok)), true)
			}
			for _, bad := range []string{
				"a\nb", "a\tb", "a\x00b", "a\x1bb", "<b>x</b>", "a<b", "a>b", "a\u202eb", "a\u00a0b", "a\u2028b",
				" a", "a ", " ", "a\xffb", "CANARY\u200b",
			} {
				c.check(t, member.message, replace(member.base, member.tag, text(member.tag, bad)), false)
			}
		})
	}
	t.Run("an explicitly empty member is an omitted one", func(t *testing.T) {
		for _, member := range members {
			if member.message == "Choice" || member.name == "group title" {
				continue // Required: a choice and a group exist to carry their text.
			}
			c.check(t, member.message, replace(member.base, member.tag, text(member.tag, "")), true)
		}
	})
}

func TestCredentialPresentationIdentifiers(t *testing.T) {
	c := newCredentialCases(t)
	for _, message := range []struct {
		name string
		tag  protowire.Number // Category and icon, as Type and Issuer number them.
		icon protowire.Number
		base []byte
	}{
		{"Type", 8, 9, c.frames["Type"]}, {"Issuer", 12, 13, c.frames["Issuer"]},
	} {
		t.Run(message.name, func(t *testing.T) {
			for _, ok := range []string{
				"token", "login", "certificate", "ssh", "cloud", "kubernetes", "database", "source-control", "other",
			} {
				c.check(t, message.name, replace(message.base, message.tag, text(message.tag, ok)), true)
			}
			for _, bad := range []string{
				"Token", "tokens", "token ", "cloud\n", "source_control", "git", "aws", "other\x00", "default", "none",
			} {
				c.check(t, message.name, replace(message.base, message.tag, text(message.tag, bad)), false)
			}
			// An icon is the ID of a glyph, never a way to fetch a picture.
			for _, ok := range []string{"key-round", "shield-check", "square-terminal", "cloud", "x1"} {
				c.check(t, message.name, replace(message.base, message.icon, text(message.icon, ok)), true)
			}
			for _, bad := range []string{
				"https://example.test/key.svg", "//example.test/key", "http://x", "data:image/svg+xml,<svg/>", "../key",
				"key/round", "key.svg", "Key", "key_round", "key round", "-key", "key-", "key--round", "1key", "é",
				"key\n", "\u202ekey",
			} {
				c.check(t, message.name, replace(message.base, message.icon, text(message.icon, bad)), false)
			}
		})
	}
	t.Run("group name", func(t *testing.T) {
		for _, bad := range []string{"Access", "access_keys", "access keys", "-a", "a-", "a--b", "0a", "a\n", "é"} {
			c.check(t, "FieldGroup", replace(c.frames["FieldGroup"], 1, text(1, bad)), false)
			c.check(t, "Field", cat(text(1, "region"), text(9, bad)), false)
		}
		c.check(t, "FieldGroup", replace(c.frames["FieldGroup"], 1, text(1, "access-keys")), true)
		c.check(t, "Field", cat(text(1, "region"), text(9, "access-keys")), true)
	})
}

func TestCredentialPresentationFieldRules(t *testing.T) {
	c := newCredentialCases(t)
	choice := func(i int) []byte { return cat(text(1, "choice"+strconv.Itoa(i)), text(2, "Choice "+strconv.Itoa(i))) }
	region := cat(text(1, "region"), text(4, "text"))
	secret := cat(text(1, "key"), uintField(2, 1))
	multiline := cat(text(1, "document"), uintField(5, 1))
	manyChoices := func(n int) []byte {
		var out []byte
		for i := range n {
			out = append(out, blob(12, choice(i))...)
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		frame  []byte
		accept bool
	}{
		{"order, none", cat(region, uintField(11, 0)), true},
		{"order, the first", cat(region, uintField(11, 1)), true},
		{"order, the last", cat(region, uintField(11, 1000)), true},
		{"order, past the last", cat(region, uintField(11, 1001)), false},
		{"order, beyond 32 bits", cat(region, uintField(11, 1<<32)), false},
		{"the most choices", cat(region, manyChoices(32)), true},
		{"too many choices", cat(region, manyChoices(33)), false},
		{"repeated choice", cat(region, blob(12, choice(1)), blob(12, choice(1))), false},
		{"choices of one value and two labels", cat(region, blob(12, cat(text(1, "a"), text(2, "A"))),
			blob(12, cat(text(1, "a"), text(2, "Another")))), false},
		{"choice with no label", cat(region, blob(12, text(1, "a"))), false},
		{"choice with no value", cat(region, blob(12, text(2, "A"))), false},
		{"choice which is not a message", cat(region, blob(12, []byte{255})), false},
		{"choice with another field", cat(region, blob(12, cat(choice(1), text(3, "x")))), false},
		{"a default", cat(region, text(10, "us-east-1")), true},
		{"a default and choices", cat(region, text(10, "us-east-1"), blob(12, choice(1))), true},
		{"a secret field with a default", cat(secret, text(10, "x")), false},
		{"a secret field with choices", cat(secret, blob(12, choice(1))), false},
		{"a multiline field with a default", cat(multiline, text(10, "x")), false},
		{"a multiline field with choices", cat(multiline, blob(12, choice(1))), false},
		{"a secret field with an empty default", cat(secret, text(10, "")), true},
		{"a secret field with a label, help and placeholder", cat(secret, text(6, "Key"), text(7, "Help"),
			text(8, "Example")), true},
		{"a secret field with a group and an order", cat(secret, text(9, "keys"), uintField(11, 3)), true},
		{"a field after the choices", cat(region, text(13, "x")), false},
	} {
		t.Run(tc.name, func(t *testing.T) { c.check(t, "Field", tc.frame, tc.accept) })
	}
}

func TestCredentialPresentationLists(t *testing.T) {
	c := newCredentialCases(t)
	group := func(i int) []byte {
		return cat(text(1, "group"+strconv.Itoa(i)), text(2, "Group "+strconv.Itoa(i)))
	}
	groups := func(n int) []byte {
		var out []byte
		for i := range n {
			out = append(out, blob(10, group(i))...)
		}
		return out
	}
	base := c.frames["Type"]
	for _, tc := range []struct {
		name   string
		frame  []byte
		accept bool
	}{
		{"the most groups", cat(base, groups(8)), true},
		{"too many groups", cat(base, groups(9)), false},
		{"repeated group", cat(base, blob(10, group(1)), blob(10, group(1))), false},
		{"groups of one name and two titles", cat(base, blob(10, cat(text(1, "a"), text(2, "A"))),
			blob(10, cat(text(1, "a"), text(2, "Another")))), false},
		{"group with no title", cat(base, blob(10, text(1, "a"))), false},
		{"group with no name", cat(base, blob(10, text(2, "A"))), false},
		{"group which is not a message", cat(base, blob(10, []byte{255})), false},
		{"group with another field", cat(base, blob(10, cat(group(1), text(4, "x")))), false},
		{"group which is not a boolean", cat(base, blob(10, cat(group(1), uintField(3, 2)))), false},
		{"a field after the groups", cat(base, text(11, "x")), false},
	} {
		t.Run(tc.name, func(t *testing.T) { c.check(t, "Type", tc.frame, tc.accept) })
	}
	// A slot carries two members of presentation; the next tag is closed.
	c.check(t, "Slot", cat(c.frames["Slot"], text(5, "x")), false)
	// What an old peer reads is unchanged: a declaration with none of it is the declaration it always was.
	for _, name := range []string{"Slot", "Field", "Type", "Issuer", "Inventory"} {
		c.check(t, name, c.frames[name], true)
	}
}
