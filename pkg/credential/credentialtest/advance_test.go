package credentialtest //nolint:testpackage // Read each watcher's own queue, not what an SDK adapter makes of it.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// queued returns what the host has already published to a watcher, without waiting for more.
func queued(t *testing.T, stream credential.ReplacementStream) []credential.Replacement {
	t.Helper()
	sub, ok := stream.(*subscription)
	if !ok {
		t.Fatal("the host's watch is not the fake host's own subscription")
	}
	var got []credential.Replacement
	for {
		select {
		case r := <-sub.updates:
			got = append(got, r)
		default:
			return got
		}
	}
}

const (
	tickParents = 6 // Groups of a parent which expires in the tick and three bindings which depend on it.
	freeSlots   = 2
)

// heard is what a slot's watcher must have been told once the tick ended.
type heard struct {
	slot string
	want credential.Replacement
}

// advanceExpectations lists, for every way one Advance can leave a replacement undeliverable, the one
// notification its watcher must hear.
func advanceExpectations() []heard {
	var out []heard
	for i := range tickParents {
		out = append(out,
			heard{fmt.Sprintf("tickparent%d", i), credential.Replacement{Revision: 2, Status: credential.StatusExpired}},
			// The replacement's parent expires in this very tick: it is never announced as active.
			heard{fmt.Sprintf("ticksingle%d", i), credential.Replacement{Revision: 3, Status: credential.StatusUnbound}},
			// A chain through that parent skips the undeliverable middle lease and announces only the last.
			heard{fmt.Sprintf("tickchain%d", i), credential.Replacement{Revision: 3, Status: credential.StatusActive}},
			// Two replacements follow in the tick; the earlier one has no parent, the last one's parent expires
			// in it. The binding ends the tick withdrawn: nothing was deliverable, so only that is announced.
			heard{fmt.Sprintf("tickmiddle%d", i), credential.Replacement{Revision: 4, Status: credential.StatusUnbound}})
	}
	// A middle lease whose parent was withdrawn before the tick ends the binding unbound, as Rotate does.
	out = append(out, heard{"earlychain", credential.Replacement{Revision: 3, Status: credential.StatusUnbound}})
	for i := range freeSlots {
		out = append(out, heard{fmt.Sprintf("free%d", i),
			credential.Replacement{Revision: 2, Status: credential.StatusActive}})
	}
	return out
}

// advanceScripts writes the leases for advanceExpectations: the tick falls ten seconds after now.
func advanceScripts(now time.Time) map[string][]credential.Lease {
	at := now.Add(10 * time.Second)
	bearer := func(value string) credential.Lease {
		return credential.Lease{Type: credential.TypeBearer, Expiry: credential.Static(),
			Material: credential.Bearer([]byte(value))}
	}
	due := func(value string, parents ...[]byte) credential.Lease {
		l := bearer(value)
		l.RenewAfter, l.ParentLeases = at, parents
		return l
	}
	scripts := make(map[string][]credential.Lease)
	for i := range tickParents {
		parent := bearer("parent")
		parent.Handle = []byte(fmt.Sprintf("handle-tick-parent-%d", i))
		parent.Expiry = credential.Until(at)
		scripts[fmt.Sprintf("tickparent%d", i)] = []credential.Lease{parent}
		replacement := bearer("replacement")
		replacement.ParentLeases = [][]byte{parent.Handle}
		scripts[fmt.Sprintf("ticksingle%d", i)] = []credential.Lease{due("current"), replacement}
		scripts[fmt.Sprintf("tickchain%d", i)] = []credential.Lease{
			due("current"), due("middle", parent.Handle), bearer("last")}
		dependent := bearer("dependent")
		dependent.ParentLeases = [][]byte{parent.Handle}
		scripts[fmt.Sprintf("tickmiddle%d", i)] = []credential.Lease{due("current"), due("middle"), dependent}
	}
	early := bearer("parent")
	early.Handle = []byte("handle-early-parent")
	scripts["earlyparent"] = []credential.Lease{early}
	scripts["earlychain"] = []credential.Lease{due("current"), due("middle", early.Handle), bearer("last")}
	for i := range freeSlots {
		scripts[fmt.Sprintf("free%d", i)] = []credential.Lease{due("current"), bearer("replacement")}
	}
	return scripts
}

// advanceRound mounts the scripts, withdraws the early parent, runs the tick and checks, binding by binding,
// exactly what each watcher heard.
func advanceRound(t *testing.T) {
	t.Helper()
	var slots []credential.Slot
	for name := range advanceScripts(time.Time{}) {
		slots = append(slots, credential.Slot{Name: name, Accepts: []string{credential.TypeBearer}})
	}
	h := Mount(t, "images", credential.PluginOpts{Slots: slots})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := h.Bind(ctx, advanceScripts(h.Now())); err != nil {
		t.Fatal("could not bind the slots")
	}
	if err := h.Withdraw("earlyparent"); err != nil {
		t.Fatal("could not withdraw the early parent")
	}
	expected := advanceExpectations()
	streams := make(map[string]credential.ReplacementStream, len(expected))
	for _, e := range expected {
		h.mu.Lock()
		ref := []byte(h.slots[e.slot].ref)
		h.mu.Unlock()
		snapshot, stream, err := callbacks{h}.Watch(ctx, ref, nil)
		if err != nil || snapshot != (credential.Replacement{Revision: 1, Status: credential.StatusActive}) {
			t.Fatal("could not open a watch on the host")
		}
		streams[e.slot] = stream
	}

	h.Advance(10 * time.Second)

	for _, e := range expected {
		if got := queued(t, streams[e.slot]); len(got) != 1 || got[0] != e.want {
			t.Fatalf("%s: the watcher heard %v, want exactly %v", e.slot, got, e.want)
		}
	}
}

// One Advance in which parents expire and the replacements of their children depend on them must publish the
// same sequence whatever order the harness visits the bindings in, and must never announce as active a
// replacement which cannot be delivered when the tick ends: neither one whose parent expires in the tick, nor
// one whose parent a withdrawal denied before it. A pair visited child first used to announce an active
// replacement and then withdraw it, while a pair visited parent first never announced it. Each round
// visits the bindings in a new order, and a chain through an undeliverable middle lease is where a visit
// order which leaked into the outcome would show.
func TestAdvanceAnnouncesOnlyReplacementsTheirParentsLeaveDeliverable(t *testing.T) {
	for range 3 {
		advanceRound(t)
	}
}
