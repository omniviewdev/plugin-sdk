package author_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// A watcher must never be told that a replacement is active when Get cannot deliver it. One Advance
// expires several parents while their children's replacements depend on them: each child hears only
// that it is unbound, whichever of the two the harness happened to visit first, and a replacement that
// stays deliverable is still announced as active.
func TestAdvanceNeverAnnouncesAReplacementItsParentLeavesUndeliverable(t *testing.T) {
	const dependent, independent = 8, 2
	var parents, children, free, all []string
	for i := range dependent {
		parents = append(parents, fmt.Sprintf("parent%d", i))
		children = append(children, fmt.Sprintf("child%d", i))
	}
	for i := range independent {
		free = append(free, fmt.Sprintf("free%d", i))
	}
	all = append(append(append(all, parents...), children...), free...)
	h := bearerConsumer(t, all...)
	ctx := providerContext(t)
	now := h.Now()
	script := make(map[string][]credential.Lease)
	for i := range dependent {
		parent := token("parent")
		parent.Handle = []byte(fmt.Sprintf("handle-parent-%d", i))
		parent.Expiry = credential.Until(now.Add(10 * time.Second))
		current, replacement := token("current"), token("replacement")
		current.RenewAfter = now.Add(10 * time.Second)
		replacement.ParentLeases = [][]byte{parent.Handle}
		script[parents[i]] = []credential.Lease{parent}
		script[children[i]] = []credential.Lease{current, replacement}
	}
	for _, name := range free {
		current, replacement := token("current"), token("replacement")
		current.RenewAfter = now.Add(10 * time.Second)
		script[name] = []credential.Lease{current, replacement}
	}
	providerOK(t, "bind", h.Bind(ctx, script))
	live := startSources(ctx, t, h, all...)
	streams := make(map[string]credential.ReplacementStream, len(all))
	for _, name := range all {
		stream, err := live[name].Watch(ctx)
		providerOK(t, "watch "+name, err)
		t.Cleanup(func() { _ = stream.Close() })
		expectWatch(t, stream, 1, credential.StatusActive)
		streams[name] = stream
	}

	h.Advance(10 * time.Second)

	for i := range dependent {
		expectWatch(t, streams[parents[i]], 2, credential.StatusExpired)
		expectWatch(t, streams[children[i]], 3, credential.StatusUnbound) // Not an Active revision 2 first.
		l, err := live[children[i]].Get(ctx)
		l.Wipe()
		if !errors.Is(err, credential.ErrCredentialRequired) {
			t.Fatalf("%s: a replacement whose parent expired was delivered: %v", children[i], err)
		}
	}
	for _, name := range free {
		expectWatch(t, streams[name], 2, credential.StatusActive)
		expectToken(ctx, t, live[name], "replacement", 2)
	}
}
