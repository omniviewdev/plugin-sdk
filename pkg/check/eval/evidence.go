package eval

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// The bounds of what a finding keeps of its evaluation.
const (
	// MaxEvidenceBytes is the cap on one evidence value, as canonical JSON. A
	// value that does not fit is replaced by an item that says so.
	MaxEvidenceBytes = 4096

	// maxJSONDepth bounds how deep a value is followed, so that a value that holds
	// itself in a cycle cannot be followed for ever.
	maxJSONDepth = 32
	// decimal and float64Bits are the base and the size that the numbers of JSON
	// are formatted in.
	decimal     = 10
	float64Bits = 64
	// unavailableText stands for a value of the message that is not available.
	unavailableText = "?"
	hexDigits       = "0123456789abcdef"
)

var (
	errTooLarge        = errors.New("the value does not fit within its cap")
	errUnrepresentable = errors.New("the value has no JSON form")
)

// jsonWriter appends canonical JSON to a buffer: object keys sorted, no HTML
// escaping, no whitespace. It stops with errTooLarge as soon as the buffer passes
// its limit, so that the work is bounded by the limit and not by the value.
type jsonWriter struct {
	buf   []byte
	limit int
}

// encodeJSON writes value as canonical JSON into dst, reusing its storage, and
// returns it. It fails with errTooLarge when the JSON would be longer than limit
// bytes and with errUnrepresentable for a value that has no JSON form: a number
// that is not finite, a type, an error, or a map whose keys are not scalars.
func encodeJSON(dst []byte, value ref.Val, limit int) ([]byte, error) {
	w := jsonWriter{buf: dst[:0], limit: limit}
	err := w.value(value, 0)
	return w.buf, err
}

func (w *jsonWriter) full() error {
	if len(w.buf) > w.limit {
		return errTooLarge
	}
	return nil
}

func (w *jsonWriter) value(value ref.Val, depth int) error {
	if depth > maxJSONDepth {
		return errUnrepresentable
	}
	switch v := value.(type) {
	case types.Bool:
		w.buf = strconv.AppendBool(w.buf, bool(v))
	case types.Int:
		w.buf = strconv.AppendInt(w.buf, int64(v), decimal)
	case types.Uint:
		w.buf = strconv.AppendUint(w.buf, uint64(v), decimal)
	case types.Double:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return errUnrepresentable
		}
		w.buf = appendFloat(w.buf, float64(v))
	case types.String:
		return w.text(string(v))
	case types.Null:
		w.buf = append(w.buf, "null"...)
	case types.Bytes:
		// Refused by their length, before their text is built.
		if base64.StdEncoding.EncodedLen(len(v)) > w.limit {
			return errTooLarge
		}
		return w.text(base64.StdEncoding.EncodeToString(v))
	case types.Timestamp:
		return w.text(v.UTC().Format(time.RFC3339Nano))
	case types.Duration:
		text, ok := v.ConvertToType(types.StringType).(types.String)
		if !ok {
			return errUnrepresentable
		}
		return w.text(string(text))
	case traits.Lister:
		return w.list(v, depth)
	case traits.Mapper:
		return w.object(v, depth)
	default:
		return errUnrepresentable
	}
	return w.full()
}

func (w *jsonWriter) list(list traits.Lister, depth int) error {
	size, ok := list.Size().(types.Int)
	if !ok || size < 0 {
		return errUnrepresentable
	}
	// Every element takes a byte and a comma, so a list that is longer than half
	// the limit cannot fit, and is not followed.
	if int64(size) > int64(w.limit) {
		return errTooLarge
	}
	w.buf = append(w.buf, '[')
	for i := range size {
		if i > 0 {
			w.buf = append(w.buf, ',')
		}
		if err := w.value(list.Get(i), depth+1); err != nil {
			return err
		}
	}
	w.buf = append(w.buf, ']')
	return w.full()
}

type member struct {
	key   string
	value ref.Val
}

func (w *jsonWriter) object(object traits.Mapper, depth int) error {
	size, ok := object.Size().(types.Int)
	if !ok || size < 0 {
		return errUnrepresentable
	}
	if int64(size) > int64(w.limit) {
		return errTooLarge
	}
	members := make([]member, 0, int(size))
	for keys := object.Iterator(); keys.HasNext() == types.True; {
		key := keys.Next()
		text, scalar := keyText(key)
		if !scalar {
			return errUnrepresentable
		}
		members = append(members, member{key: text, value: object.Get(key)})
	}
	slices.SortFunc(members, func(a, b member) int { return strings.Compare(a.key, b.key) })
	w.buf = append(w.buf, '{')
	for i, m := range members {
		if i > 0 {
			if m.key == members[i-1].key {
				return errUnrepresentable
			}
			w.buf = append(w.buf, ',')
		}
		if err := w.text(m.key); err != nil {
			return err
		}
		w.buf = append(w.buf, ':')
		if err := w.value(m.value, depth+1); err != nil {
			return err
		}
	}
	w.buf = append(w.buf, '}')
	return w.full()
}

// keyText is the text of a map key, which JSON requires to be a string. It
// reports false for a key that is not a string, a number or a boolean.
func keyText(key ref.Val) (string, bool) {
	switch k := key.(type) {
	case types.String:
		return string(k), true
	case types.Int:
		return strconv.FormatInt(int64(k), 10), true
	case types.Uint:
		return strconv.FormatUint(uint64(k), 10), true
	case types.Bool:
		return strconv.FormatBool(bool(k)), true
	default:
		return "", false
	}
}

// text appends s as a JSON string, escaped as encoding/json escapes it with HTML
// escaping off: invalid UTF-8 becomes U+FFFD, and U+2028 and U+2029 are escaped.
func (w *jsonWriter) text(s string) error {
	w.buf = append(w.buf, '"')
	for i := 0; i < len(s); {
		if len(w.buf) > w.limit {
			return errTooLarge
		}
		c := s[i]
		if c < utf8.RuneSelf {
			w.buf = appendASCII(w.buf, c)
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			w.buf = append(w.buf, `\ufffd`...)
		case r == '\u2028' || r == '\u2029':
			w.buf = append(w.buf, `\u202`...)
			w.buf = append(w.buf, hexDigits[r&0xF])
		default:
			w.buf = append(w.buf, s[i:i+size]...)
		}
		i += size
	}
	w.buf = append(w.buf, '"')
	return w.full()
}

func appendASCII(buf []byte, c byte) []byte {
	switch c {
	case '"', '\\':
		return append(buf, '\\', c)
	case '\b':
		return append(buf, '\\', 'b')
	case '\f':
		return append(buf, '\\', 'f')
	case '\n':
		return append(buf, '\\', 'n')
	case '\r':
		return append(buf, '\\', 'r')
	case '\t':
		return append(buf, '\\', 't')
	}
	if c < ' ' {
		return append(buf, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF])
	}
	return append(buf, c)
}

// appendFloat formats a finite number as encoding/json does: decimal, unless the
// magnitude is below 1e-6 or at least 1e21, and then an exponent with no leading
// zero.
func appendFloat(buf []byte, f float64) []byte {
	const (
		small = 1e-6
		large = 1e21
	)
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < small || abs >= large) {
		format = 'e'
	}
	buf = strconv.AppendFloat(buf, f, format, -1, float64Bits)
	if format == 'e' {
		// Clean up e-09 to e-9.
		if n := len(buf); n >= 4 && buf[n-4] == 'e' && buf[n-3] == '-' && buf[n-2] == '0' {
			buf[n-2] = buf[n-1]
			buf = buf[:n-1]
		}
	}
	return buf
}

// keep turns a CEL value into the JSON that a finding keeps: canonical, within
// limit bytes, and redacted. It returns the value in storage of its own, or the
// reason that no value is kept.
func (b *binding) keep(
	ctx context.Context,
	name string,
	value ref.Val,
	limit int,
) (json.RawMessage, check.Reason) {
	var err error
	b.json, err = encodeJSON(b.json, value, limit)
	switch {
	case errors.Is(err, errTooLarge):
		return nil, check.ReasonOverBudget
	case err != nil:
		return nil, check.ReasonInvalid
	}
	redacted, err := b.redactor.Redact(ctx, &b.subject, name, b.json)
	switch {
	case errors.Is(err, ErrWithheld):
		return nil, check.ReasonForbidden
	case err != nil:
		return nil, check.ReasonUnavailable
	case len(redacted) > limit:
		return nil, check.ReasonOverBudget
	case !json.Valid(redacted):
		return nil, check.ReasonUnavailable
	}
	return slices.Clone(redacted), ""
}

// evidence evaluates the evidence expressions of the program with the activation
// as it stands, and returns the items ordered by name. An expression that fails
// does not change the outcome of the check, because the predicate decided it and
// evidence only explains it: its item carries the reason and no value. Once the
// evaluation has spent all its cost, the expressions that are left are not run.
func (b *binding) evidence(ctx context.Context, p *Program) []check.EvidenceItem {
	if len(p.evidence) == 0 {
		return nil
	}
	items := make([]check.EvidenceItem, len(p.evidence))
	for i := range p.evidence {
		// The evaluation is abandoned, so what is left of the items does not matter.
		if ctx.Err() != nil {
			break
		}
		source := &p.evidence[i]
		items[i] = check.EvidenceItem{Name: source.name, Value: nil, Reason: ""}
		if b.meter.over() {
			items[i].Reason = check.ReasonOverBudget
			continue
		}
		value, fail := b.run(source.prog)
		if fail.failed() {
			items[i].Reason = fail.reason
			continue
		}
		if taken := b.capture; taken != nil && taken.active {
			taken.evidence[source.name], taken.element = value, b.act.element
		}
		items[i].Value, items[i].Reason = b.keep(ctx, source.name, value, MaxEvidenceBytes)
	}
	return items
}

// message fills in the placeholders of the message of the program. A value that
// is not available is a question mark, so that a finding is not held back by the
// evidence that explains it. The message is cut to check.MaxMessageBytes.
func (b *binding) message(ctx context.Context, p *Program, items []check.EvidenceItem) string {
	return b.fill(ctx, sentence{segments: p.segments, static: p.static}, items)
}

// reasons fills the sentences of explains of a check that fired, in the order of the check, cut and cleaned as
// the message is. They say why a link of cause holds and decide nothing: the facts that only they read are
// asked here, and their cost has a meter of its own, so that no sentence makes a verdict unknown. A sensitive
// subject gives none.
func (b *binding) reasons(ctx context.Context, p *Program, items []check.EvidenceItem) []string {
	if len(p.reasons) == 0 || b.subject.Sensitive {
		return nil
	}
	for _, name := range p.check.explained {
		b.fact(ctx, name)
	}
	b.holdFacts()
	verdict := b.meter
	b.meter = b.reasonMeter
	out := make([]string, len(p.reasons))
	for i := range p.reasons {
		out[i] = b.fill(ctx, p.reasons[i], items)
	}
	b.reasonMeter, b.meter = b.meter, verdict
	return out
}

// fill is the text of a sentence with its placeholders filled in, cut to check.MaxMessageBytes.
func (b *binding) fill(ctx context.Context, s sentence, items []check.EvidenceItem) string {
	if s.static {
		return s.segments[0].text
	}
	var out strings.Builder
	b.render(ctx, s.segments, items, &out)
	return clip(out.String())
}

// render writes the segments of a sentence with placeholders into out, and at most one byte past the cap, which
// is enough for clip to know that it cuts: a pack can repeat a placeholder many thousand times. Every path
// placeholder still runs, so that the cost does not depend on how much of the message is kept. It stops when
// ctx is done.
func (b *binding) render(ctx context.Context, segments []segment, items []check.EvidenceItem, out *strings.Builder) {
	write := func(text string) {
		out.WriteString(text[:min(len(text), check.MaxMessageBytes+1-out.Len())])
	}
	for i := range segments {
		if ctx.Err() != nil {
			return
		}
		part := &segments[i]
		full := out.Len() > check.MaxMessageBytes
		switch {
		case part.prog != nil && full:
			if !b.meter.over() {
				b.run(part.prog)
			}
		case part.prog != nil:
			write(b.quote(ctx, part))
		case full:
		case part.evidence >= 0:
			write(quoteItem(items[part.evidence]))
		default:
			write(part.text)
		}
	}
}

// quote evaluates a placeholder that reads the subject or the element of Each.
func (b *binding) quote(ctx context.Context, part *segment) string {
	if b.meter.over() {
		return unavailableText
	}
	value, fail := b.run(part.prog)
	if fail.failed() {
		return unavailableText
	}
	raw, reason := b.keep(ctx, part.text, value, MaxEvidenceBytes)
	if reason != "" {
		return unavailableText
	}
	return jsonText(raw)
}

func quoteItem(item check.EvidenceItem) string {
	if item.Reason != "" {
		return unavailableText
	}
	return jsonText(item.Value)
}

// jsonText is a JSON value as text in a sentence: a string without its quotes,
// and any other value as it is written. The value is a subject's, so its
// control and format characters are escaped.
func jsonText(raw json.RawMessage) string {
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			return printable(text)
		}
	}
	return printable(string(raw))
}

// hidden reports whether a character can break a line of text, reorder it or
// hide a part of it: a control or format character, or a line or paragraph
// separator.
func hidden(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// printable returns text with every hidden character written as \uXXXX, or as
// \UXXXXXXXX beyond the first plane.
func printable(text string) string {
	if !strings.ContainsFunc(text, hidden) {
		return text
	}
	var out strings.Builder
	for _, r := range text {
		switch {
		case !hidden(r):
			out.WriteRune(r)
		case r <= math.MaxUint16:
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			fmt.Fprintf(&out, `\U%08x`, r)
		}
	}
	return out.String()
}
