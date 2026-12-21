// Package hostgraphtest is a host graph for a plugin's tests. It holds a small graph in memory, serves it as the host
// serves it (over a real gRPC connection, through [hostgraph.RegisterServer]) and lets a test change the graph and
// watch the change, without a host:
//
//	host := hostgraphtest.New(t, "acme")
//	host.Put(hostgraphtest.Resource{Ref: hostgraphtest.Ref{Connection: "prod", Type: "widgets", Name: "w1"}})
//	host.Commit()
//	graph := host.Client() // a *hostgraph.Client over the connection: what the plugin's code reads through
//
// The double follows the contract of [hostgraph], not the host's performance or its every bound. It answers the reads
// from its own graph at the instants of its own clock, and a test moves the clock: nothing waits and nothing polls.
// A read of a key or a find by identifier answers UNSUPPORTED. Edges read in the forward sense. By default all
// populations are recorded, and first-hop and population counts answer notCounted. See [Host.SetRecorded] and
// [WithCertifiedCounts] to change those defaults.
//
// The double names a resource with its incarnation where [hostgraph] says a host does (a node, a node change, a
// version and the link of a run), and without it where a host need not: the ends of an edge change, in changes and in
// a diff, and the resource of a match. A node and a match say how the resource stands now, whatever instant the read is
// of. A diff gives each change the shorter of the distances from the root at which its two instants reach the resource.
//
// [Host.Commit] applies the staged changes at one instant and feeds the watches: a watch reads a [hostgraph.Delta]
// after each commit that touched what it follows. [Host.Reset] feeds a watch a reset, and [Host.Retire] ends every
// watch as the host does when the plugin process retires.
package hostgraphtest

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

// Tick is how far a commit moves the clock of the host.
const Tick = time.Millisecond

const bufferBytes = 1 << 20

// Ref names a resource of a connection of the plugin.
type Ref struct {
	Connection string
	Type       string
	Name       string
	Scope      []resourcev2.ScopeEntry
}

// Resource is a resource a test puts into the graph. A resource that is put again with other labels, facts or
// incarnation is a new version of it.
type Resource struct {
	Ref
	Labels map[string]string
	// Facts are the recorded facts of the resource: each value is written as JSON.
	Facts map[string]any
	// Incarnation is the plugin's identifier of the object. A resource put with another incarnation is recreated.
	Incarnation string
}

// Link is a relationship that the resource From declares to the resource To: it reads from From to To.
type Link struct {
	From, To Ref
	// Relationship is the type of the edge, such as "owns".
	Relationship string
	Label        string
}

// Run is an action run a test records, which touched the resources it names.
type Run struct {
	ID       string
	ActionID string
	Outcome  string
	// Origin.OfRun, when present, is the private ID of an earlier run, just like ID.
	Origin *hostgraph.ActionOrigin
	// Target is the resource the run was meant for.
	Target Ref
	// Affected are the resources the run changed besides the target.
	Affected []Ref
	// Finished is the instant of the run; the zero time is the instant of the host clock.
	Finished time.Time
}

type version struct {
	from, to    time.Time
	incarnation string
	labels      map[string]string
	facts       map[string]json.RawMessage
	end         hostgraph.EndReason
}

type record struct {
	ref      Ref
	versions []version
}

type edge struct {
	from, to   Ref
	rel, label string
	start, end time.Time
}

// object is an address pinned to the incarnation recorded at a given instant.
type object struct {
	ref         Ref
	incarnation string
}

type recordedRun struct {
	action    hostgraph.ActionRun
	refs      []object
	hasTarget bool // Only a recorded target occupies the first position. Other links are affected resources.
}

// Keep the log free of handles: each page and each watch gets fresh ones after admission.
type change struct {
	seq  int
	at   time.Time
	kind hostgraph.ChangeKind
	node Ref
	edge *edge
	run  *recordedRun
}

type population struct{ connection, kind string }

type op func(h *Host, at time.Time)

// Host is a host graph for one plugin, held in memory. Methods are safe for concurrent use. It implements
// [hostgraph.Service] directly, without the transport (see [Host.Service]).
type Host struct {
	mu          sync.Mutex
	plugin      string
	now         time.Time
	seq         int
	handles     map[hostgraph.Handle]object
	cursors     map[string]position
	runKey      [sha256.Size]byte
	certified   bool
	unrecorded  map[population]bool
	connections map[string]struct{}
	records     map[string]*record
	edges       []*edge
	staged      []op
	log         []change
	runs        []*recordedRun
	watches     map[*watchStream]struct{}
	retired     bool

	server *grpc.Server
	conn   *grpc.ClientConn
	client *hostgraph.Client
}

var _ hostgraph.Service = (*Host)(nil)

// Option configures a new test host.
type Option func(*Host)

// WithCertifiedCounts models a host that can prove access to every member of the populations it counts.
func WithCertifiedCounts() Option { return func(h *Host) { h.certified = true } }

// New returns a host graph for the plugin with the id plugin, serving over a connection that lives as long as the test.
func New(t testing.TB, plugin string, options ...Option) *Host {
	t.Helper()
	host := &Host{
		plugin: plugin, now: Epoch(), connections: make(map[string]struct{}), records: make(map[string]*record),
		handles: make(map[hostgraph.Handle]object), watches: make(map[*watchStream]struct{}),
		unrecorded: make(map[population]bool), cursors: make(map[string]position),
	}
	_, _ = rand.Read(host.runKey[:])
	for _, option := range options {
		option(host)
	}
	listener := bufconn.Listen(bufferBytes)
	host.server = grpc.NewServer()
	hostgraph.RegisterServer(host.server, host)
	go func() { _ = host.server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///hostgraphtest",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		t.Fatalf("hostgraphtest: %v", err)
	}
	host.conn, host.client = conn, hostgraph.NewClient(conn)
	t.Cleanup(func() {
		host.Retire()
		_ = conn.Close()
		host.server.Stop()
	})
	return host
}

// Client returns the client a plugin reads through: a [hostgraph.Client] over a real gRPC connection to this host.
func (h *Host) Client() *hostgraph.Client { return h.client }

// Service returns the host as an in-memory service, without the transport: the requests are not checked against the
// bounds, and the answers are not encoded. Read through [Host.Client] to test what a plugin reads.
func (h *Host) Service() hostgraph.Service { return h }

// Conn returns the connection that serves the host, for a test that binds it to a [hostgraph.Binding].
func (h *Host) Conn() *grpc.ClientConn { return h.conn }

// Now returns the instant of the clock of the host.
func (h *Host) Now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

// Advance moves the clock of the host forward.
func (h *Host) Advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

// Reference returns the reference of a resource as the graph names it: the plugin is the provider, the connection is
// the authority and the name is the identifier. Incarnation is left empty.
func (h *Host) Reference(ref Ref) resourcev2.ResourceReference {
	return resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{
			Provider: h.plugin, Authority: ref.Connection, Type: ref.Type, Scope: ref.Scope, ID: ref.Name,
		},
	}
}

func scopeKey(scope []resourcev2.ScopeEntry) string {
	if len(scope) == 0 {
		return ""
	}
	values := make(url.Values, len(scope))
	for _, entry := range scope {
		values.Add(entry.Dimension, entry.Value)
	}
	return values.Encode()
}

func (r Ref) key() string {
	return strings.Join([]string{r.Connection, r.Type, scopeKey(r.Scope), r.Name}, "\x00")
}

// SetRecorded controls recording of a type on a connection. An empty type controls the entire connection.
// The connection is still connected: watches can be accepted without ever hearing from it. The double has
// no live backend, so reads of a connection with recording off return UNAVAILABLE, except for Info.
func (h *Host) SetRecorded(connection, typeName string, recorded bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.known(connection)
	h.unrecorded[population{connection, typeName}] = !recorded
}

func (h *Host) recorded(ref Ref) bool {
	_, connected := h.connections[ref.Connection]
	return connected && !h.unrecorded[population{ref.Connection, ""}] &&
		!h.unrecorded[population{ref.Connection, ref.Type}]
}

func rawFacts(facts map[string]any) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(facts))
	for name, value := range facts {
		data, err := json.Marshal(value)
		if err != nil {
			panic("hostgraphtest: a fact is not JSON: " + err.Error())
		}
		out[name] = data
	}
	return out
}

func sameVersion(a, b *version) bool {
	return a.incarnation == b.incarnation && maps.Equal(a.labels, b.labels) &&
		maps.EqualFunc(a.facts, b.facts, func(x, y json.RawMessage) bool { return string(x) == string(y) })
}

// Put stages a resource: it is added, or it is a new version of the resource that is there. Commit applies it.
func (h *Host) Put(resource Resource) {
	next := version{
		incarnation: resource.Incarnation, labels: maps.Clone(resource.Labels), facts: rawFacts(resource.Facts),
	}
	h.stage(func(h *Host, at time.Time) { h.put(resource.Ref, next, at) })
}

// Remove stages the removal of a resource and of the edges that touch it.
func (h *Host) Remove(ref Ref) {
	h.stage(func(h *Host, at time.Time) { h.remove(ref, hostgraph.EndRemoved, at) })
}

// Link stages a relationship between two resources. Plugin reads cannot follow cross-connection edges:
// Link refuses one with INVALID_REQUEST and stages nothing.
func (h *Host) Link(link Link) error {
	if link.From.Connection != link.To.Connection {
		return differentConnections()
	}
	h.stage(func(h *Host, at time.Time) {
		if !h.recorded(link.From) || !h.recorded(link.To) {
			return
		}
		for _, held := range h.edges {
			if held.end.IsZero() && held.from.key() == link.From.key() && held.to.key() == link.To.key() &&
				held.rel == link.Relationship && held.label == link.Label {
				return
			}
		}
		added := &edge{from: link.From, to: link.To, rel: link.Relationship, label: link.Label, start: at}
		h.edges = append(h.edges, added)
		h.record(change{at: at, edge: added, kind: hostgraph.ChangeAdded})
	})
	return nil
}

// Unlink stages the end of the relationships of a type between two resources.
func (h *Host) Unlink(from, to Ref, relationship string) {
	h.stage(func(h *Host, at time.Time) {
		for _, held := range h.edges {
			if held.end.IsZero() && held.from.key() == from.key() && held.to.key() == to.key() &&
				held.rel == relationship {
				h.endEdge(held, at)
			}
		}
	})
}

// RecordRun records an action run, at once: it is not staged.
func (h *Host) RecordRun(run Run) {
	h.mu.Lock()
	defer h.mu.Unlock()
	finished := run.Finished
	if finished.IsZero() {
		finished = h.now
	}
	held := &recordedRun{action: hostgraph.ActionRun{
		RunID: h.runName(run.ID), ActionID: run.ActionID, ActorKind: "person",
		Started: finished, Finished: finished, Outcome: run.Outcome,
	}}
	if run.Origin != nil {
		origin := *run.Origin
		if origin.OfRun != "" {
			origin.OfRun = h.runName(origin.OfRun)
		}
		held.action.Origin = &origin
	}
	held.hasTarget = h.recorded(run.Target)
	if held.hasTarget {
		held.refs = append(held.refs, h.objectAt(run.Target, finished))
	}
	for _, ref := range run.Affected {
		if h.recorded(ref) {
			held.refs = append(held.refs, h.objectAt(ref, finished))
		}
	}
	if len(held.refs) == 0 {
		return
	}
	h.runs = append(h.runs, held)
	h.record(change{at: finished, run: held})
	h.publish(len(h.log) - 1)
}

func (h *Host) runName(id string) string {
	const rowBytes = 16
	mac := hmac.New(sha256.New, h.runKey[:])
	_, _ = io.WriteString(mac, id)
	return hex.EncodeToString(mac.Sum(nil)[:rowBytes])
}

func (h *Host) stage(apply op) {
	h.mu.Lock()
	h.staged = append(h.staged, apply)
	h.mu.Unlock()
}

func (h *Host) known(connection string) {
	h.connections[connection] = struct{}{}
}

func (h *Host) put(ref Ref, next version, at time.Time) {
	h.known(ref.Connection)
	if !h.recorded(ref) {
		return
	}
	held := h.records[ref.key()]
	if held == nil {
		held = &record{ref: ref}
		h.records[ref.key()] = held
	}
	next.from = at
	if last := h.liveVersion(held, at); last != nil {
		if sameVersion(last, &next) {
			return
		}
		last.to = at
		last.end = hostgraph.EndChanged
		kind := hostgraph.ChangeModified
		if last.incarnation != next.incarnation {
			last.end, kind = hostgraph.EndRecreated, hostgraph.ChangeAdded
		}
		held.versions = append(held.versions, next)
		h.record(change{at: at, node: ref, kind: kind})
		return
	}
	held.versions = append(held.versions, next)
	h.record(change{at: at, node: ref, kind: hostgraph.ChangeAdded})
}

func (h *Host) remove(ref Ref, reason hostgraph.EndReason, at time.Time) {
	held := h.records[ref.key()]
	if held == nil {
		return
	}
	last := h.liveVersion(held, at)
	if last == nil {
		return
	}
	last.to, last.end = at, reason
	h.record(change{at: at, node: ref, kind: hostgraph.ChangeRemoved})
	for _, held := range h.edges {
		if held.end.IsZero() && (held.from.key() == ref.key() || held.to.key() == ref.key()) {
			h.endEdge(held, at)
		}
	}
}

func (h *Host) endEdge(held *edge, at time.Time) {
	held.end = at
	h.record(change{at: at, edge: held, kind: hostgraph.ChangeRemoved})
}

// newest includes the last recorded version of a removed resource, as the host's incarnation check does.
func newest(held *record, at time.Time) *version {
	if held == nil {
		return nil
	}
	for i := len(held.versions) - 1; i >= 0; i-- {
		if !held.versions[i].from.After(at) {
			return &held.versions[i]
		}
	}
	return nil
}

func (h *Host) liveVersion(held *record, at time.Time) *version {
	v := newest(held, at)
	if v == nil || !h.recorded(held.ref) || !v.to.IsZero() && !v.to.After(at) {
		return nil
	}
	return v
}

// edgeChange names the two ends of the edge by their addresses alone: the history that a host reads keeps no
// incarnation for the end of an edge, and the contract asks for none.
func (h *Host) edgeChange(held *edge, kind hostgraph.ChangeKind, at time.Time) *hostgraph.EdgeChange {
	return &hostgraph.EdgeChange{
		Kind:   kind,
		At:     at,
		Source: h.resourceOf(object{ref: held.from}),
		Target: h.resourceOf(object{ref: held.to}),
		Type:   held.rel,
		Label:  held.label,
		Sense:  hostgraph.SenseForward, Origin: hostgraph.OriginStored,
	}
}

func (h *Host) record(entry change) {
	entry.seq = h.seq + 1
	h.log = append(h.log, entry)
}

func (h *Host) publish(first int) {
	if first == len(h.log) {
		return
	}
	h.seq++
	for watch := range h.watches {
		watch.feed(h.log[first:])
	}
}

// Commit applies the staged changes at the instant of the clock, moves the clock on by [Tick], feeds the watches the
// changes they follow, and returns the instant of the commit.
func (h *Host) Commit() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := h.now
	first := len(h.log)
	for _, apply := range h.staged {
		apply(h, at)
	}
	h.staged = nil
	h.now = at.Add(Tick)
	h.publish(first)
	return at
}

// Reset tells every watch that its picture may be stale and that it should read again.
func (h *Host) Reset(cause hostgraph.ResetCause) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for watch := range h.watches {
		connections := h.watched(watch)
		if len(connections) != 0 {
			watch.push(hostgraph.Delta{
				Cursor: h.issue(watch.position, h.seq), Settled: h.now,
				Reset: &hostgraph.Reset{Cause: cause, Connections: connections},
			})
		}
	}
}

func (h *Host) watched(watch *watchStream) []hostgraph.WatchedConnection {
	names := make([]string, 0, len(h.connections))
	for connection := range h.connections {
		if watch.follows(connection) {
			names = append(names, connection)
		}
	}
	slices.Sort(names)
	out := make([]hostgraph.WatchedConnection, len(names))
	for i, name := range names {
		out[i] = hostgraph.WatchedConnection{Plugin: h.plugin, Connection: name}
	}
	return out
}

// Retire ends every watch as the host does when the plugin process retires: Recv returns io.EOF, and a watch taken
// afterwards is refused with UNAVAILABLE.
func (h *Host) Retire() {
	h.mu.Lock()
	h.retired = true
	watches := slices.Collect(maps.Keys(h.watches))
	h.watches = make(map[*watchStream]struct{})
	h.mu.Unlock()
	for _, watch := range watches {
		watch.end(io.EOF)
	}
}

func (h *Host) objectAt(ref Ref, at time.Time) object {
	id := object{ref: ref}
	if v := newest(h.records[ref.key()], at); v != nil {
		id.incarnation = v.incarnation
	}
	return id
}

func (h *Host) resourceAt(ref Ref, at time.Time) hostgraph.Resource {
	return h.resourceOf(h.objectAt(ref, at))
}

// stateNow says how the object that a read returned stands now, whatever the instant of the read: it is live when
// that object exists, historical when its name exists as another object, and removed when nothing of that name does.
func (h *Host) stateNow(id object) hostgraph.NodeState {
	current := h.liveVersion(h.records[id.ref.key()], h.now)
	switch {
	case current == nil:
		return hostgraph.NodeRemoved
	case current.incarnation != id.incarnation:
		return hostgraph.NodeHistorical
	default:
		return hostgraph.NodeLive
	}
}

func (h *Host) referenceOf(id object) resourcev2.ResourceReference {
	reference := h.Reference(id.ref)
	if id.incarnation != "" {
		reference.Incarnation = &id.incarnation
	}
	return reference
}

func (h *Host) resourceOf(id object) hostgraph.Resource {
	reference := h.referenceOf(id)
	key, err := resourcev2.AddressKey(reference.Address)
	if err != nil {
		panic("hostgraphtest: " + err.Error())
	}
	// A random capability in this host's table binds both the address and the incarnation without disclosing either.
	handle := hostgraph.Handle(rand.Text())
	h.handles[handle] = id
	return hostgraph.Resource{
		PluginID: h.plugin, Connection: id.ref.Connection, Reference: &reference, AddressKey: key, Handle: handle,
	}
}

func forbidden() error {
	return resourcev2.NewError("FORBIDDEN", "The plugin may not read this connection.")
}

func notFound() error {
	return resourcev2.NewError("NOT_FOUND", "No history was found for this request.")
}

func invalidRequest(sentence string) error { return resourcev2.NewError("INVALID_REQUEST", sentence) }

func unsupported(what string) error {
	return resourcev2.NewError("UNSUPPORTED", "The test host does not hold "+what+".")
}

// connection checks that the plugin may read a connection: its own plugin's, and a connection the graph holds.
func (h *Host) connection(plugin, connection string) error {
	if plugin != "" && connection == "" {
		return invalidRequest("Name a plugin and a connection together, or neither.")
	}
	if plugin != "" && plugin != h.plugin {
		return forbidden()
	}
	if _, held := h.connections[connection]; !held {
		return resourcev2.NewError("UNAVAILABLE", "The connection is not connected.")
	}
	return nil
}

func differentConnections() error {
	return invalidRequest("The two resources are read through one connection.")
}

func noRecording() error {
	return resourcev2.NewError("UNAVAILABLE", "No history is recorded for this request.")
}

// An empty connection asks about the union of the plugin's connections.
func (h *Host) readsAny(connection string) bool {
	for _, held := range h.records {
		if (connection == "" || held.ref.Connection == connection) && h.recorded(held.ref) {
			return true
		}
	}
	return false
}

func (h *Host) historyOf(target hostgraph.Target) error {
	if err := h.connection(target.PluginID, target.Connection); err != nil {
		return err
	}
	return h.requireRecording(target.Connection)
}

func (h *Host) requireRecording(connection string) error {
	if !h.readsAny(connection) {
		return noRecording()
	}
	return nil
}

// resolve retains the incarnation the caller named. Run history uses it even after the object was replaced.
func (h *Host) resolve(target hostgraph.Target) (object, error) {
	if target.Handle != "" {
		if target.PluginID != "" || target.Connection != "" || target.Reference != nil {
			return object{}, invalidRequest("A handle names a resource alone.")
		}
		id, found := h.handles[target.Handle]
		if !found {
			return object{}, notFound()
		}
		return id, nil
	}
	if err := h.connection(target.PluginID, target.Connection); err != nil {
		return object{}, err
	}
	if target.Reference == nil {
		return object{}, invalidRequest("A resource is required.")
	}
	address := target.Reference.Address
	id := object{ref: Ref{Connection: target.Connection, Type: address.Type, Name: address.ID, Scope: address.Scope}}
	if target.Reference.Incarnation != nil {
		id.incarnation = *target.Reference.Incarnation
	}
	return id, nil
}

func (h *Host) stale(id object, at time.Time) bool {
	if id.incarnation == "" {
		return false
	}
	recorded := h.objectAt(id.ref, at).incarnation
	return recorded != "" && recorded != id.incarnation
}

func (h *Host) recordedObject(target hostgraph.Target) (object, error) {
	id, err := h.resolve(target)
	if err != nil {
		return object{}, err
	}
	if err = h.requireRecording(id.ref.Connection); err != nil {
		return object{}, err
	}
	if !h.recorded(id.ref) {
		return object{}, notFound()
	}
	return id, nil
}

func (h *Host) target(target hostgraph.Target, at time.Time) (Ref, error) {
	id, err := h.recordedObject(target)
	if err != nil {
		return Ref{}, err
	}
	if h.stale(id, at) {
		return Ref{}, notFound()
	}
	return id.ref, nil
}

// at is the instant of a read.
func (h *Host) at(at time.Time) time.Time {
	if at.IsZero() {
		return h.now
	}
	return at
}

func (h *Host) page(truncated bool, causes ...hostgraph.Cause) hostgraph.Page {
	return hostgraph.Page{
		Settled:    h.now,
		Truncation: hostgraph.Truncation{Truncated: truncated, Causes: causes},
	}
}

// Like a handle, a cursor is an opaque capability in one Host's table. Keep only the digest of the
// request, not its slices or maps: callers can reuse and change a request after each page.
type position struct {
	binding [sha256.Size]byte
	offset  int
	horizon int // Changes keeps the first page's upper bound in the commit log.
}

func (h *Host) issue(pos position, offset int) string {
	pos.offset = offset
	text := rand.Text()
	h.cursors[text] = pos
	return text
}

// Open before computing reach, even for a request naming a different connection. Encoding JSON orders
// label keys, preserves list order and includes all filters, including new ones added to the request.
func (h *Host) open(text, method string, fields any) (position, error) {
	data, err := json.Marshal([]any{method, fields})
	if err != nil {
		return position{}, invalidRequest("The request is not valid.")
	}
	binding := sha256.Sum256(data)
	if text == "" {
		return position{binding: binding}, nil
	}
	pos, ok := h.cursors[text]
	if !ok || pos.binding != binding {
		return position{}, invalidRequest("The cursor is not one this call gave.")
	}
	return pos, nil
}

// A cursor binds to the resolved reference, including its incarnation, not to the random spelling of a handle.
func (h *Host) boundTarget(target hostgraph.Target) hostgraph.Target {
	if id, ok := h.handles[target.Handle]; ok {
		ref := h.referenceOf(id)
		target = hostgraph.Target{Connection: id.ref.Connection, Reference: &ref}
	}
	if target.PluginID == h.plugin {
		target.PluginID = ""
	}
	return target
}

func (h *Host) boundConnections(named []hostgraph.WatchConnection) []hostgraph.WatchConnection {
	var normalized []hostgraph.WatchConnection
	for i := range named {
		if named[i].PluginID == h.plugin {
			if normalized == nil {
				normalized = slices.Clone(named)
			}
			normalized[i].PluginID = ""
		}
	}
	if normalized != nil {
		return normalized
	}
	return named
}

func boundTime(at time.Time) time.Time { return at.UTC().Truncate(time.Microsecond) }

func (h *Host) historyPosition(r hostgraph.HistoryRequest) (position, error) {
	text := r.Cursor
	r.Cursor, r.Limit = "", 0 // Unlike other reads, history can change page size between pages.
	r.Target, r.From, r.To = h.boundTarget(r.Target), boundTime(r.From), boundTime(r.To)
	return h.open(text, "History", &r)
}

func (h *Host) findPosition(r hostgraph.FindRequest) (position, error) {
	text := r.Cursor
	r.Cursor, r.Target, r.At = "", h.boundTarget(r.Target), boundTime(r.At)
	return h.open(text, "Find", &r)
}

func (h *Host) changesPosition(r hostgraph.ChangesRequest) (position, error) {
	text := r.Cursor
	r.Cursor, r.Connections = "", h.boundConnections(r.Connections)
	r.Target, r.From, r.To = h.boundTarget(r.Target), boundTime(r.From), boundTime(r.To)
	pos, err := h.open(text, "Changes", &r)
	if text == "" {
		pos.horizon = len(h.log)
	}
	return pos, err
}

func (h *Host) runsPosition(r hostgraph.ActionRunsRequest) (position, error) {
	text := r.Cursor
	r.Cursor = ""
	r.Target, r.From, r.To = h.boundTarget(r.Target), boundTime(r.From), boundTime(r.To)
	return h.open(text, "ActionRuns", &r)
}

func (h *Host) watchPosition(r hostgraph.WatchRequest) (position, error) {
	text := r.Cursor
	r.Cursor, r.Connections = "", h.boundConnections(r.Connections)
	if r.Root != nil {
		root := *r.Root
		root.Target = h.boundTarget(root.Target)
		r.Root = &root
	}
	pos, err := h.open(text, "Watch", &r)
	if text == "" {
		pos.offset = h.seq
	}
	return pos, err
}

// paged cuts a list to the page that the limit and verified position name.
func paged[T any](h *Host, pos position, list []T, limit, most, def int) ([]T, string, error) {
	start := pos.offset
	if start > len(list) {
		return nil, "", resourcev2.NewError("RESET_REQUIRED", "The connection changed between pages.")
	}
	if limit == 0 {
		limit = def
	}
	limit = min(limit, most)
	end := min(start+limit, len(list))
	next := ""
	if end < len(list) {
		next = h.issue(pos, end)
	}
	return list[start:end], next, nil
}
