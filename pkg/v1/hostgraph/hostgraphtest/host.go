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
// What it does not hold, it says: a read of a key, a find by identifier and a count by a fact answer UNSUPPORTED.
// Edges read in the forward sense. Every resource is recorded and every population is observed since the first
// commit that holds it.
//
// [Host.Commit] applies the staged changes at one instant and feeds the watches: a watch reads a [hostgraph.Delta]
// after each commit that touched what it follows. [Host.Reset] feeds a watch a reset, and [Host.Retire] ends every
// watch as the host does when the plugin process retires.
package hostgraphtest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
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
	// Attributes are the facts of the edge: each value is written as JSON.
	Attributes map[string]any
}

// Run is an action run a test records, which touched the resources it names.
type Run struct {
	ID       string
	ActionID string
	Outcome  string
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
	attributes json.RawMessage
	start, end time.Time
}

// change is one entry of the log that a commit appends and that the changes and the watches read.
type change struct {
	seq  int
	at   time.Time
	node *hostgraph.NodeChange
	edge *hostgraph.EdgeChange
	// refs are the resources the entry is about, which the scope of a read selects by.
	refs []Ref
}

type op func(h *Host, at time.Time)

// Host is a host graph for one plugin, held in memory. Methods are safe for concurrent use. It implements
// [hostgraph.Service] directly, without the transport (see [Host.Service]).
type Host struct {
	mu          sync.Mutex
	plugin      string
	now         time.Time
	seq         int
	handles     int
	connections map[string]struct{}
	records     map[string]*record
	edges       []*edge
	staged      []op
	log         []change
	runs        []hostgraph.ActionRun
	runRefs     map[string][]Ref
	watches     map[*watchStream]struct{}
	retired     bool

	server *grpc.Server
	conn   *grpc.ClientConn
	client *hostgraph.Client
}

var _ hostgraph.Service = (*Host)(nil)

// New returns a host graph for the plugin with the id plugin, serving over a connection that lives as long as the test.
func New(t testing.TB, plugin string) *Host {
	t.Helper()
	host := &Host{
		plugin: plugin, now: Epoch(), connections: make(map[string]struct{}), records: make(map[string]*record),
		runRefs: make(map[string][]Ref), watches: make(map[*watchStream]struct{}),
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

func (r Ref) key() string {
	scope := make([]string, len(r.Scope))
	for i, entry := range r.Scope {
		scope[i] = entry.Dimension + "=" + entry.Value
	}
	slices.Sort(scope)
	return strings.Join([]string{r.Connection, r.Type, strings.Join(scope, "&"), r.Name}, "\x00")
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

// Link stages a relationship between two resources.
func (h *Host) Link(link Link) {
	attributes := json.RawMessage(nil)
	if len(link.Attributes) != 0 {
		data, err := json.Marshal(link.Attributes)
		if err != nil {
			panic("hostgraphtest: an attribute is not JSON: " + err.Error())
		}
		attributes = data
	}
	h.stage(func(h *Host, at time.Time) {
		for _, held := range h.edges {
			if held.end.IsZero() && held.from.key() == link.From.key() && held.to.key() == link.To.key() &&
				held.rel == link.Relationship && string(held.attributes) == string(attributes) {
				return
			}
		}
		h.edges = append(
			h.edges,
			&edge{
				from:       link.From,
				to:         link.To,
				rel:        link.Relationship,
				label:      link.Label,
				attributes: attributes,
				start:      at,
			},
		)
		h.record(at, nil, h.edgeChange(h.edges[len(h.edges)-1], hostgraph.ChangeAdded, at), link.From, link.To)
	})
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
	h.runs = append(h.runs, hostgraph.ActionRun{
		RunID:     run.ID,
		ActionID:  run.ActionID,
		ActorKind: "person",
		Started:   finished,
		Finished:  finished,
		Outcome:   run.Outcome,
	})
	h.runRefs[run.ID] = append([]Ref{run.Target}, run.Affected...)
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
		h.record(at, h.nodeChange(ref, kind, at), nil, ref)
		return
	}
	held.versions = append(held.versions, next)
	h.record(at, h.nodeChange(ref, hostgraph.ChangeAdded, at), nil, ref)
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
	h.record(at, h.nodeChange(ref, hostgraph.ChangeRemoved, at), nil, ref)
	for _, held := range h.edges {
		if held.end.IsZero() && (held.from.key() == ref.key() || held.to.key() == ref.key()) {
			h.endEdge(held, at)
		}
	}
}

func (h *Host) endEdge(held *edge, at time.Time) {
	held.end = at
	h.record(at, nil, h.edgeChange(held, hostgraph.ChangeRemoved, at), held.from, held.to)
}

// liveVersion is the version of a record that is current at an instant, or nil.
func (h *Host) liveVersion(held *record, at time.Time) *version {
	for i := len(held.versions) - 1; i >= 0; i-- {
		candidate := &held.versions[i]
		if !candidate.from.After(at) && (candidate.to.IsZero() || candidate.to.After(at)) {
			return candidate
		}
	}
	return nil
}

func (h *Host) nodeChange(ref Ref, kind hostgraph.ChangeKind, at time.Time) *hostgraph.NodeChange {
	return &hostgraph.NodeChange{Kind: kind, At: at, Resource: h.resourceOf(ref)}
}

func (h *Host) edgeChange(held *edge, kind hostgraph.ChangeKind, at time.Time) *hostgraph.EdgeChange {
	return &hostgraph.EdgeChange{
		Kind:   kind,
		At:     at,
		Source: h.resourceOf(held.from),
		Target: h.resourceOf(held.to),
		Type:   held.rel,
		Label:  held.label,
		Sense:  hostgraph.SenseForward, Origin: hostgraph.OriginStored,
	}
}

func (h *Host) record(at time.Time, node *hostgraph.NodeChange, edge *hostgraph.EdgeChange, refs ...Ref) {
	h.log = append(h.log, change{seq: h.seq + 1, at: at, node: node, edge: edge, refs: refs})
}

// Commit applies the staged changes at the instant of the clock, moves the clock on by [Tick], feeds the watches the
// changes they follow, and returns the instant of the commit.
func (h *Host) Commit() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := h.now
	first := len(h.log)
	pre := h.snapshot(at)
	for _, apply := range h.staged {
		apply(h, at)
	}
	h.staged = nil
	h.seq++
	h.now = at.Add(Tick)
	post := h.snapshot(at)
	for watch := range h.watches {
		watch.feed(h.log[first:], pre, post)
	}
	return at
}

// Reset tells every watch that its picture may be stale and that it should read again.
func (h *Host) Reset(cause hostgraph.ResetCause) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for watch := range h.watches {
		watch.push(hostgraph.Delta{
			Cursor: strconv.Itoa(h.seq), Settled: h.now,
			Reset: &hostgraph.Reset{Cause: cause, Connections: h.watched(watch)},
		})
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

// snapshot is the set of the resources that exist at an instant.
func (h *Host) snapshot(at time.Time) map[string]Ref {
	out := make(map[string]Ref, len(h.records))
	for key, held := range h.records {
		if h.liveVersion(held, at) != nil {
			out[key] = held.ref
		}
	}
	return out
}

// Resource names, handles and targets.

func (h *Host) resourceOf(ref Ref) hostgraph.Resource {
	reference := h.Reference(ref)
	if held := h.records[ref.key()]; held != nil && len(held.versions) != 0 {
		if latest := held.versions[len(held.versions)-1]; latest.incarnation != "" {
			reference.Incarnation = &latest.incarnation
		}
	}
	key, err := resourcev2.AddressKey(reference.Address)
	if err != nil {
		panic("hostgraphtest: " + err.Error())
	}
	h.handles++
	return hostgraph.Resource{
		PluginID: h.plugin, Connection: ref.Connection, Reference: &reference, AddressKey: key,
		Handle: hostgraph.Handle(
			"h" + strconv.Itoa(h.handles) + "." + base64.RawURLEncoding.EncodeToString([]byte(ref.key())),
		),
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
	if plugin != "" && plugin != h.plugin {
		return forbidden()
	}
	if _, held := h.connections[connection]; !held {
		return forbidden()
	}
	return nil
}

// target resolves a target to a resource of the graph.
func (h *Host) target(target hostgraph.Target) (Ref, error) {
	if target.Handle != "" {
		_, encoded, found := strings.Cut(string(target.Handle), ".")
		if !found {
			return Ref{}, notFound()
		}
		decoded, err := base64.RawURLEncoding.DecodeString(encoded)
		held := h.records[string(decoded)]
		if err != nil || held == nil {
			return Ref{}, notFound()
		}
		return held.ref, nil
	}
	if err := h.connection(target.PluginID, target.Connection); err != nil {
		return Ref{}, err
	}
	if target.Reference == nil {
		return Ref{}, invalidRequest("A resource is required.")
	}
	address := target.Reference.Address
	return Ref{Connection: target.Connection, Type: address.Type, Name: address.ID, Scope: address.Scope}, nil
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

// paged cuts a list to the page a limit and a cursor name, and returns the cursor of the page that follows.
func paged[T any](list []T, limit, most, def int, cursor string) ([]T, string, error) {
	start := 0
	if cursor != "" {
		offset, err := strconv.Atoi(strings.TrimPrefix(cursor, "c"))
		if err != nil || !strings.HasPrefix(cursor, "c") || offset < 0 || offset > len(list) {
			return nil, "", invalidRequest("A cursor is the text a page gave.")
		}
		start = offset
	}
	if limit == 0 {
		limit = def
	}
	limit = min(limit, most)
	end := min(start+limit, len(list))
	next := ""
	if end < len(list) {
		next = "c" + strconv.Itoa(end)
	}
	return list[start:end], next, nil
}
