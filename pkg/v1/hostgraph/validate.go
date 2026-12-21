package hostgraph

import (
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// invalid is the error of a request that is not valid: the SDK refuses it before it is sent, and the server refuses it
// before the host's service sees it.
func invalid(sentence string) error {
	return resourcev2.NewError("INVALID_REQUEST", sentence)
}

// resourceRule says whether a call names a resource in a target.
type resourceRule int

const (
	resourceRequired resourceRule = iota
	resourceForbidden
	resourceOptional
)

// sized holds a request to [MaxRequestBytes], the bound of its whole encoding. The bounds of the parts leave a few
// open, such as the identifier in the reference of a resource, and this is the one that holds them.
func sized(message proto.Message) error {
	if proto.Size(message) > MaxRequestBytes {
		return invalid("A request is at most " + itoa(MaxRequestBytes) + " bytes.")
	}
	return nil
}

func validText(text string) bool {
	return len(text) <= MaxText && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func validTextOf(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// texts checks a list of names: at most limit of them, each present and valid text.
func texts(list []string, limit int, what string) error {
	if len(list) > limit {
		return invalid("A request names at most " + itoa(limit) + " " + what + ".")
	}
	for _, text := range list {
		if text == "" || !validText(text) {
			return invalid("Each of the " + what + " is valid text of at most " + itoa(MaxText) + " bytes.")
		}
	}
	return nil
}

func itoa(n int) string { return strconv.Itoa(n) }

func validLabelValue(value string) bool {
	if len(value) > MaxLabelValueBytes || !utf8.ValidString(value) {
		return false
	}
	for i := range len(value) {
		if value[i] < ' ' || value[i] == '\x7f' {
			return false
		}
	}
	return true
}

func depths(up, down int) error {
	if up < 0 || down < 0 || up > MaxNeighbourhoodDepth || down > MaxNeighbourhoodDepth {
		return invalid("Up and down are from zero to " + itoa(MaxNeighbourhoodDepth) + ".")
	}
	return nil
}

// A zero Go time is absent. A present instant must fit a protobuf timestamp and survive conversion
// to a positive number of history microseconds.
func validateInstant(at time.Time) error {
	if !at.IsZero() && !representable(at) {
		return requestError(wireError("an instant cannot be represented"))
	}
	return nil
}

func window(from, to time.Time) error {
	if err := validateInstant(from); err != nil {
		return err
	}
	if err := validateInstant(to); err != nil {
		return err
	}
	return requestError(checkWindow(from, to))
}

// page checks the size and the cursor of a page.
func page(limit, most int, cursor string, cursorBytes int) error {
	if limit < 0 || limit > most {
		return invalid("A page holds from zero to " + itoa(most) + " entries.")
	}
	if !validTextOf(cursor, cursorBytes) {
		return invalid("A cursor is the text a page gave.")
	}
	return nil
}

// validateHandle checks a target that names a resource by a handle.
func (t Target) validateHandle(rule resourceRule) error {
	if t.PluginID != "" || t.Connection != "" || t.Reference != nil {
		return invalid("A handle names a resource alone: leave the plugin, the connection and the reference out.")
	}
	if rule == resourceForbidden {
		return invalid("This read is about a connection, and a handle names a resource.")
	}
	if !validTextOf(string(t.Handle), MaxHandleBytes) {
		return invalid("A handle is the text an answer gave.")
	}
	return nil
}

func (t Target) validate(rule resourceRule, connection bool) error {
	if t.Handle != "" {
		return t.validateHandle(rule)
	}
	if !validText(t.PluginID) || !validText(t.Connection) {
		return invalid("A plugin and a connection are valid text of at most " + itoa(MaxText) + " bytes.")
	}
	if t.PluginID != "" && t.Connection == "" {
		return invalid("Name a plugin and a connection together, or neither.")
	}
	if connection && t.Connection == "" {
		return invalid("A connection is required.")
	}
	switch rule {
	case resourceRequired:
		if t.Reference == nil {
			return invalid("A resource is required.")
		}
	case resourceForbidden:
		if t.Reference != nil {
			return invalid("This read is about a connection: it names no resource.")
		}
	case resourceOptional:
	}
	if t.Reference != nil {
		if t.Connection == "" {
			return invalid("A resource is named through a connection.")
		}
		if _, err := resourcev2.ToProtoResourceReference(*t.Reference); err != nil {
			return invalid("The reference of the resource is not valid.")
		}
	}
	return nil
}

// named says whether the target names a resource.
func (t Target) named() bool { return t.Reference != nil || t.Handle != "" }

func (r InfoRequest) validate() error {
	return (Target{PluginID: r.PluginID, Connection: r.Connection}).validate(resourceForbidden, false)
}

func (r NeighbourhoodRequest) validate() error {
	if err := r.Target.validate(resourceRequired, true); err != nil {
		return err
	}
	if err := depths(r.Up, r.Down); err != nil {
		return err
	}
	if err := texts(r.Relationships, MaxRelationshipFilters, "relationships"); err != nil {
		return err
	}
	if err := texts(r.Attributes, MaxAttributeNames, "facts"); err != nil {
		return err
	}
	if r.CountBy != "" && (!r.Counts || !validText(r.CountBy)) {
		return invalid("A count by a fact needs a count, and a fact is valid text.")
	}
	if r.MaxNodes < 0 || r.MaxNodes > MaxNeighbourhoodNodes {
		return invalid("A neighbourhood holds at most " + itoa(MaxNeighbourhoodNodes) + " nodes.")
	}
	return validateInstant(r.At)
}

func (r HistoryRequest) validate() error {
	if err := r.Target.validate(resourceRequired, true); err != nil {
		return err
	}
	if err := window(r.From, r.To); err != nil {
		return err
	}
	if err := texts(r.Attributes, MaxAttributeNames, "facts"); err != nil {
		return err
	}
	if r.Count && (len(r.Attributes) != 0 || r.Limit != 0 || r.Cursor != "") {
		return invalid("A count of versions has no facts, no page and no cursor.")
	}
	return page(r.Limit, MaxHistoryVersions, r.Cursor, MaxCursorBytes)
}

// connectionTargets checks the connections a read of populations names: each type counts as a connection.
func connectionTargets(connections []WatchConnection) error {
	targets := 0
	for i := range connections {
		connection := &connections[i]
		if !validText(connection.PluginID) || connection.Connection == "" || !validText(connection.Connection) {
			return invalid("A connection is named by valid text of at most " + itoa(MaxText) + " bytes.")
		}
		if err := texts(connection.Types, MaxWatchTargets, "types"); err != nil {
			return err
		}
		if err := validQueryScope(connection.Scope); err != nil {
			return err
		}
		targets += max(1, len(connection.Types))
		if targets > MaxWatchTargets {
			return invalid("A read names at most " + itoa(MaxWatchTargets) + " connections and types.")
		}
	}
	return nil
}

func validQueryScope(scope resourcev2.QueryScope) error {
	if err := resourcev2.ValidateScope(scope); err != nil {
		return invalid("The scope of a connection is not valid.")
	}
	for _, constraint := range scope {
		if !validText(constraint.Dimension) {
			return invalid("A watch scope is made of valid text.")
		}
		if constraint.Values != nil {
			for _, value := range *constraint.Values {
				if !validText(value) {
					return invalid("A watch scope is made of valid text.")
				}
			}
		}
	}
	return nil
}

func validScopeEntries(scope []resourcev2.ScopeEntry) error {
	if len(scope) == 0 {
		return nil
	}
	size := len(scope) - 1 // '&' separators in the canonical scope key
	seen := make(map[string]bool, len(scope))
	for _, entry := range scope {
		if entry.Dimension == "" || seen[entry.Dimension] || !validText(entry.Dimension) || !validText(entry.Value) {
			return invalid("A scope names each dimension once, with a dimension that is not empty.")
		}
		seen[entry.Dimension] = true
		size += len(url.QueryEscape(entry.Dimension)) + len("=") + len(url.QueryEscape(entry.Value))
	}
	if size > MaxText {
		return invalid("A scope is valid text of at most " + itoa(MaxText) + " bytes.")
	}
	return nil
}

func (r ChangesRequest) validate() error {
	if err := r.Target.validate(resourceOptional, false); err != nil {
		return err
	}
	if err := depths(r.Up, r.Down); err != nil {
		return err
	}
	if err := texts(r.Relationships, MaxRelationshipFilters, "relationships"); err != nil {
		return err
	}
	if r.Target.named() {
		if len(r.Connections) != 0 {
			return invalid("A read of one resource names no connections.")
		}
	} else if r.Target.Connection != "" || r.Up != 0 || r.Down != 0 || len(r.Relationships) != 0 {
		return invalid("A read of populations names no resource, no depth and no relationships.")
	}
	if err := connectionTargets(r.Connections); err != nil {
		return err
	}
	if err := window(r.From, r.To); err != nil {
		return err
	}
	return page(r.Limit, MaxChangeEntries, r.Cursor, MaxWatchCursorBytes)
}

func (r DiffRequest) validate() error {
	if err := r.Target.validate(resourceRequired, true); err != nil {
		return err
	}
	if err := depths(r.Up, r.Down); err != nil {
		return err
	}
	if err := texts(r.Relationships, MaxRelationshipFilters, "relationships"); err != nil {
		return err
	}
	if r.From.IsZero() {
		return invalid("A diff names the earlier instant.")
	}
	return window(r.From, r.To)
}

func (r FindKey) validate() error {
	if r.Kind == "" || !validText(r.Kind) || strings.HasPrefix(r.Kind, "@") ||
		r.Value == "" || !validTextOf(r.Value, MaxKeyValueBytes) ||
		!validText(r.Relationship) || strings.Contains(r.Relationship, "/") ||
		(r.Relationship != "" && len(r.Kind)+len(r.Relationship)+len("@/") > MaxText) {
		return invalid("A key is a kind and a value, and the relationship of a reference when it refers to the value.")
	}
	return nil
}

func (r FindRequest) validate() error {
	if err := r.Target.validate(resourceForbidden, true); err != nil {
		return err
	}
	if !validText(r.Type) || !validText(r.Prefix) || !validText(r.Name) {
		return invalid("A type, a prefix and a name are valid text of at most " + itoa(MaxText) + " bytes.")
	}
	if err := validScopeEntries(r.Scope); err != nil {
		return err
	}
	if err := validateInstant(r.At); err != nil {
		return err
	}
	if r.Count == nil && r.Type == "" && len(r.Scope) != 0 {
		return invalid("A scope is the scope of a type: name the type.")
	}
	if err := texts(r.Attributes, MaxAttributeNames, "facts"); err != nil {
		return err
	}
	if err := page(r.Limit, MaxFindResults, r.Cursor, MaxCursorBytes); err != nil {
		return err
	}
	if err := r.filters(); err != nil {
		return err
	}
	return r.exclusions()
}

func (r FindRequest) filters() error {
	if len(r.Labels) > MaxFindLabels {
		return invalid("A find names at most " + itoa(MaxFindLabels) + " labels.")
	}
	for key, value := range r.Labels {
		if key == "" || !validText(key) || !validLabelValue(value) {
			return invalid("A label is a key and a value of valid text.")
		}
	}
	if r.Key != nil {
		if err := r.Key.validate(); err != nil {
			return err
		}
	}
	if !validTextOf(r.Identifier, MaxIdentifierBytes) {
		return invalid("An identifier is valid text of at most " + itoa(MaxIdentifierBytes) + " bytes.")
	}
	if r.Type == "" && r.Count == nil && r.Name == "" && len(r.Labels) == 0 && r.Key == nil && r.Identifier == "" {
		return invalid("A find names a type, or a name, labels, a key or an identifier.")
	}
	return nil
}

// exclusions holds the forms of a find apart: an identifier is found in one page, and a count names the scope and the
// instant and nothing else.
func (r FindRequest) exclusions() error {
	if r.Identifier != "" && (r.Name != "" || len(r.Labels) != 0 || r.Key != nil || r.Cursor != "" || r.Count != nil) {
		return invalid("An identifier is not combined with a name, labels, a key, a count or a cursor.")
	}
	if r.Count == nil {
		return nil
	}
	if r.Type != "" || r.Limit != 0 || r.Prefix != "" || r.Name != "" || len(r.Labels) != 0 || r.Key != nil ||
		r.Cursor != "" || r.IncludeRemoved || len(r.Attributes) != 0 {
		return invalid("A count names the scope and the instant, and nothing else.")
	}
	if len(r.Count.Types) == 0 {
		return invalid("A count names the types to count.")
	}
	return texts(r.Count.Types, MaxCountTypes, "types")
}

func (r PathRequest) validate() error {
	if err := sameConnection(r.From, r.To); err != nil {
		return err
	}
	if r.Direction != PathDown && r.Direction != PathAny {
		return invalid("A path says whether it crosses a relationship against its sense: down or any.")
	}
	if r.Hops < 0 || r.Hops > MaxPathHops {
		return invalid("A path crosses from zero to " + itoa(MaxPathHops) + " relationships.")
	}
	if err := validateInstant(r.At); err != nil {
		return err
	}
	return texts(r.Relationships, MaxRelationshipFilters, "relationships")
}

// sameConnection checks the two ends of a read about how two resources are related: both are resources, and when
// both are named by reference they are of one connection. It compares the connections and not the plugins. A plugin
// leaves its own id out or states it, and the SDK does not know that id: only the host does. So the plugin of each end
// goes to the host as it is, and the host takes an empty plugin and its own for one and refuses any other with
// FORBIDDEN.
func sameConnection(from, to Target) error {
	if err := from.validate(resourceRequired, true); err != nil {
		return err
	}
	if err := to.validate(resourceRequired, true); err != nil {
		return err
	}
	if from.Handle == "" && to.Handle == "" && from.Connection != to.Connection {
		return invalid("The two resources are read through one connection.")
	}
	return nil
}

func (r ExplainRequest) validate() error {
	if err := sameConnection(r.From, r.To); err != nil {
		return err
	}
	if r.Hops < 0 || r.Hops > MaxPathHops {
		return invalid("An explanation crosses from zero to " + itoa(MaxPathHops) + " relationships.")
	}
	return validateInstant(r.At)
}

func validUnits(units []Unit) error {
	for i := range units {
		if units[i].Type == "" || !validText(units[i].Type) {
			return invalid("A unit names a type.")
		}
		if err := validScopeEntries(units[i].Scope); err != nil {
			return err
		}
	}
	return nil
}

func (r CoverageRequest) validate() error {
	if err := r.Target.validate(resourceForbidden, true); err != nil {
		return err
	}
	if len(r.Units) > MaxCoverageUnits {
		return invalid("A coverage names at most " + itoa(MaxCoverageUnits) + " populations.")
	}
	if err := validUnits(r.Units); err != nil {
		return err
	}
	if !validText(r.Type) || (r.Type != "" && len(r.Units) != 0) {
		return invalid("A type limits a discovery, and a read that names populations discovers none.")
	}
	return window(r.From, r.To)
}

func (r CatalogRequest) validate() error {
	return r.Target.validate(resourceForbidden, false)
}

func (r ActionRunsRequest) validate() error {
	if err := r.Target.validate(resourceOptional, true); err != nil {
		return err
	}
	if r.Target.named() {
		if len(r.Units) != 0 {
			return invalid(
				"A read of the runs of one resource names no unit: name a connection for the runs of populations.",
			)
		}
		if reference := r.Target.Reference; reference != nil &&
			(reference.Incarnation == nil || *reference.Incarnation == "") {
			return invalid("The runs of a resource need its incarnation.")
		}
	}
	if len(r.Units) > MaxCoverageUnits {
		return invalid("A read names at most " + itoa(MaxCoverageUnits) + " populations.")
	}
	if err := validUnits(r.Units); err != nil {
		return err
	}
	if err := window(r.From, r.To); err != nil {
		return err
	}
	return page(r.Limit, MaxActionRuns, r.Cursor, MaxCursorBytes)
}

func (r WatchRequest) validate() error {
	if !validTextOf(r.Cursor, MaxWatchCursorBytes) {
		return invalid("A cursor is the text a delta gave.")
	}
	if r.Root == nil {
		return connectionTargets(r.Connections)
	}
	if len(r.Connections) != 0 {
		return invalid("A watch of one resource's neighbourhood names no other connection.")
	}
	if err := r.Root.Target.validate(resourceRequired, true); err != nil {
		return err
	}
	if err := depths(r.Root.Up, r.Root.Down); err != nil {
		return err
	}
	return texts(r.Root.Relationships, MaxRelationshipFilters, "relationships")
}

// The response words this SDK understands. Requests, such as PathDirection above, remain strict.

func (c Cause) valid() bool {
	switch c {
	case CauseDepth, CauseNodes, CauseEdges, CauseFanOut, CauseRows, CauseScan:
		return true
	}
	return false
}

func (r SkipReason) valid() bool {
	switch r {
	case SkipNotConnected, SkipNotObserved, SkipNeverRecorded, SkipNotPermitted, SkipCapped:
		return true
	}
	return false
}

func (r UnreadReason) valid() bool { return r == UnreadPending || r == UnreadRefused }

func (s NodeState) valid() bool {
	switch s {
	case NodeLive, NodeHistorical, NodeRemoved:
		return true
	}
	return false
}

func (s Sense) valid() bool {
	switch s {
	case SenseForward, SenseInverse, SenseSymmetric:
		return true
	}
	return false
}

func (o Origin) valid() bool { return o == OriginStored || o == OriginLive }

func (d CountDirection) valid() bool { return d == CountDown || d == CountUp }

func (r CountReason) valid() bool {
	switch r {
	case CountPending, CountRefused, CountNeverRecorded, CountNotCounted:
		return true
	}
	return false
}

func (k ChangeKind) valid() bool {
	switch k {
	case ChangeAdded, ChangeRemoved, ChangeModified:
		return true
	}
	return false
}

func (r EndReason) valid() bool {
	switch r {
	case EndChanged, EndRemoved, EndRecreated, EndAbsent, EndUnknown:
		return true
	}
	return false
}

func (r ExplainReason) valid() bool {
	switch r {
	case ExplainOutOfReach, ExplainNotRecorded, ExplainUnrelated:
		return true
	}
	return false
}

func (c ResetCause) valid() bool {
	switch c {
	case ResetReach, ResetExpired, ResetCleared, ResetRules, ResetOverflow, ResetUnavailable:
		return true
	}
	return false
}

func (r UnavailableReason) valid() bool {
	return r == ReasonOff || r == ReasonFile || r == ReasonNotInBuild
}
