package resourcev2

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	logging "github.com/omniviewdev/plugin-sdk/log"
)

// The limits of an [ActivityRun]. Sizes are in bytes of UTF-8, and MaxActivityRunBytes is of its JSON.
// The bytes often end a run first: an item with a resource and a message takes about 500, so some 110 of them fit.
const (
	MaxActivityRunBytes     = 65536
	MaxActivityPhases       = 16
	MaxActivityGroups       = 64
	MaxActivityItems        = 200
	MaxActivityLogLines     = 50
	MaxActivityLogLineBytes = 512

	maxActivityIDBytes      = 512
	maxActivityTitleBytes   = 256
	maxActivityWordBytes    = 64
	maxActivityMessageBytes = 256
	// maxActivityLogBytes is the part of the run that the log can take while the other parts need the room.
	maxActivityLogBytes = 16384
	// maxActivityGroupBytes is the part that phases and groups leave to the items.
	maxActivityGroupBytes = 32768
	maxActivityPhaseBytes = maxActivityGroupBytes / 2
)

// ActivityState is how one phase, group or item of an [ActivityRun] stands.
type ActivityState string

const (
	// ActivityWaiting: its turn has not come.
	ActivityWaiting ActivityState = "waiting"
	ActivityRunning ActivityState = "running"
	// ActivityBlocked: it cannot get further, such as a rollout past its deadline or an eviction that a budget refuses.
	// It may go on trying, or this may be its last word.
	ActivityBlocked ActivityState = "blocked"
	ActivityDone    ActivityState = "done"
	ActivityFailed  ActivityState = "failed"
	// ActivityUnknown: nobody knows whether it happened, such as a request that got no answer. A host also reads a
	// state that it does not know as this one, so that a later state does not cost an older host the report.
	ActivityUnknown ActivityState = "unknown"
	// ActivitySkipped: it will not run. For work that a person stopped before it ran, set the reason "Stopped".
	ActivitySkipped ActivityState = "skipped"
)

// ActivityRun is the work behind an activity, for the page of that one run. Every part is optional, and a report
// replaces the whole run. A report without one leaves the run as it was.
//
// It is only shown: whatever is in it, the report and the work go on, see WithBoundedRun. Send it a few times a second
// at most, as one report can be 128 KB.
//
// Only a person sees it. It is never given to an agent, and the host stores no line of Log. It is no place for a
// secret all the same: name objects and causes, never a value.
type ActivityRun struct {
	// Phases are the steps of the work in their order.
	Phases []ActivityPhase `json:"phases,omitempty"`
	// Groups are what Items belong to: the workloads of a release, the tables of an import.
	Groups []ActivityGroup `json:"groups,omitempty"`
	// Items are the single things the work is about.
	Items []ActivityItem `json:"items,omitempty"`
	// MorePhases, MoreGroups and MoreItems are how many are not sent.
	MorePhases uint32 `json:"morePhases,omitempty"`
	MoreGroups uint32 `json:"moreGroups,omitempty"`
	MoreItems  uint32 `json:"moreItems,omitempty"`
	// Log is the end of what the work writes, oldest line first. For the log of a resource, set Resource instead.
	Log []string `json:"log,omitempty"`
}

// ActivityPhase is one step of the work. The times are RFC 3339.
type ActivityPhase struct {
	// ID tells the parts of one kind apart. It is at most 512 bytes and is not shown when there is a title.
	ID    string        `json:"id"`
	Title string        `json:"title"`
	State ActivityState `json:"state"`
	// Reason is one short word for the state, such as "Timeout".
	Reason  string `json:"reason,omitempty"`
	Started string `json:"started,omitempty"`
	Ended   string `json:"ended,omitempty"`
	// Until is when the work gives this phase up.
	Until string `json:"until,omitempty"`
}

// ActivityGroup is a set of items with its own count. The counts are of all its items, not of those that were sent.
type ActivityGroup struct {
	ID string `json:"id"`
	// Phase is the ID of the phase it belongs to, if it belongs to one: a rollback works on what the upgrade did.
	Phase string        `json:"phase,omitempty"`
	Title string        `json:"title"`
	Kind  string        `json:"kind,omitempty"`
	State ActivityState `json:"state"`
	// Reason is one short word for the state, such as "CrashLoopBackOff".
	Reason string `json:"reason,omitempty"`
	// Message is one line more, such as "Attempt 2 of 3".
	Message string `json:"message,omitempty"`
	Done    uint32 `json:"done,omitempty"`
	Failed  uint32 `json:"failed,omitempty"`
	Total   uint32 `json:"total,omitempty"`
	// Old is how many of the things that are replaced are still there.
	Old      uint32             `json:"old,omitempty"`
	Resource *ResourceReference `json:"resource,omitempty"`
}

// ActivityItem is one thing the work is about: a Pod, a file, a row.
type ActivityItem struct {
	ID string `json:"id"`
	// Group is the ID of its group, if it has one.
	Group string        `json:"group,omitempty"`
	Title string        `json:"title"`
	State ActivityState `json:"state"`
	// Old marks a thing that is being replaced.
	Old    bool   `json:"old,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Message is one line more, such as "Row 812: no such date".
	Message string `json:"message,omitempty"`
	// Resource is the resource it is, of the connection of the activity. The host opens it and its log.
	Resource *ResourceReference `json:"resource,omitempty"`
}

// WithoutRun is the presentation without its run, as a reader that does not know it gets it.
func (p ActivityPresentation) WithoutRun() ActivityPresentation {
	p.Run = nil
	return p
}

// WithBoundedRun is the presentation as a plugin sends it: its run as [BoundActivityRun] makes it, within what the rest
// of the presentation leaves room for. A run is only shown, so nothing in it ever costs the report or the work: what is
// wrong is left out, and the first mistake of the author is logged once.
func (p ActivityPresentation) WithBoundedRun() ActivityPresentation { return p.withRunOf(false) }

// WithReceivedRun is the presentation as a host reads it: WithBoundedRun, and a state that this SDK does not know is
// [ActivityUnknown], since a plugin with a later SDK can send one.
func (p ActivityPresentation) WithReceivedRun() ActivityPresentation { return p.withRunOf(true) }

func (p ActivityPresentation) withRunOf(received bool) ActivityPresentation {
	if p.Run == nil {
		return p
	}
	rest, err := json.Marshal(p.WithoutRun())
	if err != nil {
		return p.WithoutRun() // Validation refuses the rest.
	}
	const member = len(`,"run":`)
	bounds := activityBounds{received: received}
	run := bounds.run(*p.Run, min(MaxActivityRunBytes, MaxActivityPresentationBytes-len(rest)-member))
	if !received && bounds.mistake != "" {
		activityMistake.Do(func() {
			logging.Default().Warnw(context.Background(), "a part of an activity run was left out", "part", bounds.mistake)
		})
	}
	p.Run = &run
	if run.empty() || ValidateActivityPresentation(p) != nil {
		p.Run = nil
	}
	return p
}

//nolint:gochecknoglobals // A mistake in the code of a plugin comes with every report: one line tells it.
var activityMistake sync.Once

func (r *ActivityRun) empty() bool {
	return len(r.Phases) == 0 && len(r.Groups) == 0 && len(r.Items) == 0 && len(r.Log) == 0 &&
		r.MorePhases == 0 && r.MoreGroups == 0 && r.MoreItems == 0
}

// UnmarshalJSON reads a run of any later SDK: a member that this one does not know is skipped, and a run that cannot be
// read is an empty one, which is none. It never fails, as the report around it is not worth less for it.
func (r *ActivityRun) UnmarshalJSON(data []byte) error {
	type wire ActivityRun
	var v wire
	if err := json.Unmarshal(data, &v); err != nil {
		v = wire{}
	}
	*r = ActivityRun(v)
	return nil
}

// BoundActivityRun is a copy of the run within the limits and without what is wrong, as the SDK sends it and the host
// keeps it. Too many parts are cut: what failed, is unknown or is blocked is kept first, every group keeps an item, and
// what is left keeps its order. A part is left out that has no ID, an ID that is too long or that came before, no title
// and no ID to show, or no known state. MorePhases, MoreGroups and MoreItems count all that is not there. A time, a
// link, a phase or a group that is wrong costs only itself. Text becomes one line without control characters.
func BoundActivityRun(run ActivityRun) ActivityRun {
	var bounds activityBounds
	return bounds.run(run, MaxActivityRunBytes)
}

// activityBounds makes a run fit. Received says that the run is of another process, whose SDK may be a later one.
type activityBounds struct {
	received bool
	mistake  string // The first thing that only the code of the author can have done wrong, without any of its text.
}

func (b *activityBounds) run(run ActivityRun, room int) ActivityRun {
	const envelope = 256 // The names of the members, their brackets and the counts.
	room -= envelope
	var out ActivityRun
	var used int
	out.Phases, used = pickActivity(b.phases(run.Phases), MaxActivityPhases, min(room, maxActivityPhaseBytes),
		func(v ActivityPhase) ActivityState { return v.State }, nil)
	out.MorePhases = moreActivity(run.MorePhases, len(run.Phases)-len(out.Phases))
	room -= used
	out.Groups, used = pickActivity(
		b.groups(run.Groups, out.Phases),
		MaxActivityGroups,
		min(room, maxActivityGroupBytes),
		func(v ActivityGroup) ActivityState { return v.State },
		nil,
	)
	out.MoreGroups = moreActivity(run.MoreGroups, len(run.Groups)-len(out.Groups))
	room -= used
	out.Log, used = boundActivityLog(run.Log, min(room, maxActivityLogBytes))
	room -= used
	out.Items, _ = pickActivity(b.items(run.Items, out.Groups), MaxActivityItems, room,
		func(v ActivityItem) ActivityState { return v.State }, func(v ActivityItem) string { return v.Group })
	out.MoreItems = moreActivity(run.MoreItems, len(run.Items)-len(out.Items))
	return out
}

func moreActivity(said uint32, left int) uint32 {
	return uint32(min(uint64(said)+uint64(left), math.MaxUint32)) //nolint:gosec // It is no less than nothing left out.
}

func (b *activityBounds) wrong(part, what string) {
	if b.mistake == "" {
		b.mistake = part + ": " + what
	}
}

// part checks what every part has, and says whether the part stays.
func (b *activityBounds) part(seen map[string]bool, name, id string, title, reason *string, state *ActivityState) bool {
	if b.received && *state != "" && activityRank(*state) < 0 {
		*state = ActivityUnknown
	}
	*title = activityLine(*title, maxActivityTitleBytes)
	if *title == "" {
		*title = activityLine(id, maxActivityTitleBytes)
	}
	*reason = activityLine(*reason, maxActivityWordBytes)
	switch {
	case !validActivityID(id):
		b.wrong(name, "no ID, or one that is too long or no UTF-8")
	case *title == "":
		b.wrong(name, "no title")
	case activityRank(*state) < 0:
		b.wrong(name, "no state that there is")
	case seen[id]:
		b.wrong(name, "an ID that came before")
	default:
		seen[id] = true
		return true
	}
	return false
}

func (b *activityBounds) phases(phases []ActivityPhase) []ActivityPhase {
	out := make([]ActivityPhase, 0, len(phases))
	seen := make(map[string]bool, len(phases))
	for _, v := range phases {
		if !b.part(seen, "phase", v.ID, &v.Title, &v.Reason, &v.State) {
			continue
		}
		for _, at := range []*string{&v.Started, &v.Ended, &v.Until} {
			if !validActivityTime(*at) {
				b.wrong("phase", "a time that is not RFC 3339")
				*at = ""
			}
		}
		out = append(out, v)
	}
	return out
}

func (b *activityBounds) groups(groups []ActivityGroup, phases []ActivityPhase) []ActivityGroup {
	steps := make(map[string]bool, len(phases))
	for _, v := range phases {
		steps[v.ID] = true
	}
	out := make([]ActivityGroup, 0, len(groups))
	seen := make(map[string]bool, len(groups))
	for _, v := range groups {
		if !b.part(seen, "group", v.ID, &v.Title, &v.Reason, &v.State) {
			continue
		}
		v.Kind = activityLine(v.Kind, maxActivityWordBytes)
		v.Message = activityLine(v.Message, maxActivityMessageBytes)
		if !steps[v.Phase] {
			v.Phase = ""
		}
		if uint64(v.Done)+uint64(v.Failed) > uint64(v.Total) {
			v.Total = 0 // It was not given, or the set shrank below what is done: how many there are is not known.
		}
		v.Resource = b.reference("group", v.Resource)
		out = append(out, v)
	}
	return out
}

func (b *activityBounds) items(items []ActivityItem, groups []ActivityGroup) []ActivityItem {
	kept := make(map[string]bool, len(groups))
	for _, v := range groups {
		kept[v.ID] = true
	}
	out := make([]ActivityItem, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, v := range items {
		if !b.part(seen, "item", v.ID, &v.Title, &v.Reason, &v.State) {
			continue
		}
		v.Message = activityLine(v.Message, maxActivityMessageBytes)
		if !kept[v.Group] {
			v.Group = ""
		}
		v.Resource = b.reference("item", v.Resource)
		out = append(out, v)
	}
	return out
}

func (b *activityBounds) reference(part string, v *ResourceReference) *ResourceReference {
	if v == nil {
		return nil
	}
	if !validActivityReference(v) {
		b.wrong(part, "a resource that is not valid")
		return nil
	}
	out := *v
	out.Address.Scope = slices.Clone(out.Address.Scope)
	if out.Incarnation != nil {
		out.Incarnation = new(*out.Incarnation)
	}
	return &out
}

// boundActivityLog keeps the last lines whose JSON fits room.
func boundActivityLog(log []string, room int) ([]string, int) {
	used := 0
	lines := make([]string, 0, min(len(log), MaxActivityLogLines))
	for _, line := range log[max(len(log)-MaxActivityLogLines, 0):] {
		lines = append(lines, activityLine(line, MaxActivityLogLineBytes))
	}
	first := len(lines)
	for first > 0 {
		size := activityJSONSize(lines[first-1])
		if used+size > room {
			break
		}
		used += size
		first--
	}
	if first == len(lines) {
		return nil, 0
	}
	return lines[first:], used
}

// pickActivity keeps at most limit values whose JSON fits room, in their order. The most telling states are kept first,
// and before all others the most telling value of each group.
func pickActivity[T any](
	values []T,
	limit, room int,
	state func(T) ActivityState,
	group func(T) string,
) ([]T, int) {
	var kept []T
	used := 0
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(
		order,
		func(a, b int) int { return activityRank(state(values[a])) - activityRank(state(values[b])) },
	)
	if group != nil {
		seen := map[string]bool{"": true}
		var leading, rest []int
		for _, i := range order {
			if name := group(values[i]); !seen[name] {
				seen[name] = true
				leading = append(leading, i)
			} else {
				rest = append(rest, i)
			}
		}
		order = slices.Concat(leading, rest)
	}
	var chosen []int
	for _, i := range order {
		if len(chosen) == limit {
			break
		}
		size := activityJSONSize(values[i])
		if used+size > room {
			break
		}
		used += size
		chosen = append(chosen, i)
	}
	slices.Sort(chosen)
	for _, i := range chosen {
		kept = append(kept, values[i])
	}
	return kept, used
}

func activityRank(state ActivityState) int {
	return slices.Index(
		[]ActivityState{
			ActivityFailed, ActivityUnknown,
			ActivityBlocked,
			ActivityRunning,
			ActivityWaiting,
			ActivityDone,
			ActivitySkipped,
		},
		state,
	)
}

func activityJSONSize(v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return MaxActivityRunBytes
	}
	return len(data) + len(",")
}

// sequenceStarts are the escape character and the single characters that start a control sequence or a string.
const sequenceStarts = "\x1b\u0090\u0098\u009b\u009d\u009e\u009f"

// activityLine is text as one line of at most limit bytes: no escape sequence, no control or formatting character (a
// direction mark, a zero width space), and white space as single spaces.
func activityLine(text string, limit int) string {
	if isActivityLine(text) {
		return cutActivityText(text, limit)
	}
	var out strings.Builder
	space := false
	for i := 0; i < len(text) && out.Len() < limit; {
		r, size := utf8.DecodeRuneInString(text[i:])
		i += size
		switch {
		case strings.ContainsRune(sequenceStarts, r):
			i += controlLength(r, text[i:])
		case unicode.IsSpace(r):
			space = out.Len() > 0
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
		default:
			if space {
				out.WriteByte(' ')
				space = false
			}
			out.WriteRune(r)
		}
	}
	return cutActivityText(out.String(), limit)
}

// controlLength is the length of what follows a control character that starts a sequence, and belongs to it: a control
// sequence up to its last byte, a string (a title, a link) up to its end, or one character. What has no end is all of
// it.
func controlLength(kind rune, text string) int {
	const (
		escape, bell     = '\x1b', '\a'
		control          = '\u009b'
		stringEnd        = '\u009c'
		firstFinal       = 0x40
		lastFinal        = 0x7e
		lastIntermediate = 0x2f
		stringEndBytes   = 2
	)
	at := 0
	if kind == escape {
		for at < len(text) && text[at] >= ' ' && text[at] <= lastIntermediate {
			at++
		}
		r, size := utf8.DecodeRuneInString(text[at:])
		at += size
		switch r {
		case '[':
			kind = control
		case ']', 'P', 'X', '^', '_':
			kind = stringEnd
		default:
			return at
		}
	}
	if kind == control {
		for ; at < len(text); at++ {
			if text[at] >= firstFinal && text[at] <= lastFinal {
				return at + 1
			}
		}
		return at
	}
	for i, r := range text[at:] {
		switch r {
		case bell, stringEnd:
			return at + i + utf8.RuneLen(r)
		case escape:
			return min(len(text), at+i+stringEndBytes) // It ends with an escape character and a backslash.
		}
	}
	return len(text)
}

func isActivityLine(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	space := true // A space at the start is one too many.
	for _, r := range text {
		if r == ' ' {
			if space {
				return false
			}
			space = true
			continue
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return false
		}
		space = false
	}
	return text == "" || !space
}

func cutActivityText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return strings.TrimSuffix(text[:limit], " ")
}

func validateActivityRun(run ActivityRun) error {
	valid := len(run.Phases) <= MaxActivityPhases && len(run.Groups) <= MaxActivityGroups &&
		len(run.Items) <= MaxActivityItems && len(run.Log) <= MaxActivityLogLines &&
		validActivityPhases(run.Phases) && validActivityItems(run) &&
		!slices.ContainsFunc(run.Log, func(v string) bool { return !boundedActivityLine(v, MaxActivityLogLineBytes) })
	if valid {
		encoded, err := json.Marshal(run)
		valid = err == nil && len(encoded) <= MaxActivityRunBytes
	}
	if !valid {
		return NewError("INVALID_REQUEST", "Invalid activity run.")
	}
	return nil
}

func validActivityPhases(phases []ActivityPhase) bool {
	ids := make(map[string]bool, len(phases))
	for _, v := range phases {
		if !validActivityPart(v.ID, v.Title, v.State, v.Reason) || ids[v.ID] {
			return false
		}
		ids[v.ID] = true
		for _, at := range []string{v.Started, v.Ended, v.Until} {
			if !validActivityTime(at) {
				return false
			}
		}
	}
	return true
}

func validActivityItems(run ActivityRun) bool {
	steps := map[string]bool{"": true}
	for _, v := range run.Phases {
		steps[v.ID] = true
	}
	named := map[string]bool{"": true}
	for _, v := range run.Groups {
		if !validActivityPart(v.ID, v.Title, v.State, v.Reason) || named[v.ID] || !steps[v.Phase] ||
			!boundedActivityLine(v.Message, maxActivityMessageBytes) ||
			!boundedActivityLine(v.Kind, maxActivityWordBytes) ||
			v.Total != 0 && uint64(v.Done)+uint64(v.Failed) > uint64(v.Total) || !validActivityReference(v.Resource) {
			return false
		}
		named[v.ID] = true
	}
	ids := make(map[string]bool, len(run.Items))
	for _, v := range run.Items {
		if !validActivityPart(v.ID, v.Title, v.State, v.Reason) || ids[v.ID] || !named[v.Group] ||
			!boundedActivityLine(v.Message, maxActivityMessageBytes) || !validActivityReference(v.Resource) {
			return false
		}
		ids[v.ID] = true
	}
	return true
}

func validActivityPart(id, title string, state ActivityState, reason string) bool {
	return validActivityID(id) && title != "" &&
		boundedActivityLine(title, maxActivityTitleBytes) && boundedActivityLine(reason, maxActivityWordBytes) &&
		activityRank(state) >= 0
}

// An ID is never shown and never changed, since two that become one would hide a part.
func validActivityID(id string) bool {
	return id != "" && len(id) <= maxActivityIDBytes && utf8.ValidString(id)
}

func validActivityTime(at string) bool {
	_, err := time.Parse(time.RFC3339, at)
	return at == "" || err == nil
}

func validActivityReference(v *ResourceReference) bool {
	return v == nil || v.Address.Provider != "" && v.Address.Type != "" && v.Address.ID != "" &&
		ValidateAddress(v.Address) == nil
}

func boundedActivityLine(text string, limit int) bool {
	return len(text) <= limit && isActivityLine(text)
}
