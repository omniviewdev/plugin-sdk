package credentialtest

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

var (
	errProfileBusy = errors.New("credential test profile operation already in progress")
	errScript      = errors.New("invalid credential test script")
)

func (h *Harness) beginProfile() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return credential.ErrSourceRetired
	}
	if h.controller == nil {
		return credential.ErrNoSourceContext
	}
	if !h.changing.CompareAndSwap(false, true) {
		return errProfileBusy
	}
	return nil
}

// Bind replaces the complete slot set for the single test profile. It revokes
// old references before stopping the native client, installs fresh references
// at a strictly newer binding revision, and never starts a client implicitly.
// Even removing and recreating the profile does not reuse a reference or revision.
// Mount already ran the protocol bind; Bind attaches this script to the profile's slots.
//
// Supply each declared slot's leases in delivery order; an undeclared slot
// is credential.ErrUnknownSlot. Every lease needs a type its slot accepts,
// material which is present, within the SDK's size limits and, for a canonical
// type, complete, an expiry (Until, Static or UnknownUntilRejected) and, if it
// names one, a revocation class the SDK defines.
// Revisions must strictly increase. A handle or parent that an earlier
// withdrawal or replacement denied is refused, including one denied while Bind
// runs: the check is repeated where the references publish, under the lock the
// withdrawal takes, so Bind never succeeds for a lease whose parent is denied.
// A script that breaks a rule fails
// here, naming the lease's position and the rule, never later as an opaque delivery
// failure. An omitted handle, revision, issuer or revocation class defaults
// to a fresh handle, the next revision, the test issuer or TTLBound respectively.
// Not every lease the SDK can never deliver is caught here: one whose expiry lies beyond its maximum
// lifetime when it is delivered, whose renew-after hint lies beyond its expiry, or whose issuer reference
// names no plugin or no issuer passes Bind and fails every Get with the Internal class.
// These are the rules of a consumer's script. The leases a test hands an issuer as Attempt.Inputs are
// not checked this way: the SDK's adapter refuses a defective input only when the issuer fetches it.
// The fake host borrows the supplied lease bytes read-only until Retire returns;
// the real transport delivers fresh caller-owned bytes on every successful Get.
func (h *Harness) Bind(ctx context.Context, slots map[string][]credential.Lease) error {
	if err := h.beginProfile(); err != nil {
		return err
	}
	defer h.changing.Store(false)
	names := slices.Sorted(maps.Keys(slots))
	bindings := make(map[string]*binding, len(names))
	refs := make([]credential.SourceRef, 0, len(names))
	for _, name := range names {
		i := slices.IndexFunc(h.inventory.Slots, func(slot credential.Slot) bool { return slot.Name == name })
		if i < 0 {
			return credential.ErrUnknownSlot
		}
		b, err := h.script(name, h.inventory.Slots[i].Accepts, slots[name], false)
		if err != nil {
			return err
		}
		bindings[name] = b
		refs = append(refs, credential.SourceRef{Slot: name, Ref: []byte(b.ref)})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.detach(ctx); err != nil {
		return err
	}
	if err := h.controller.ApplyConnections(ctx, []types.Connection{{ID: profile}}); err != nil {
		return resourceError(err)
	}
	if _, err := h.controller.StopConnection(ctx, profile); err != nil {
		return resourceError(err)
	}
	if h.beforePublish != nil {
		h.beforePublish() // Test barrier; only in-package tests set it.
	}
	h.mu.Lock()
	if h.retired {
		h.mu.Unlock()
		return credential.ErrSourceRetired
	}
	h.started = false // StopConnection above ended the old generation.
	// A withdrawal can land between the script's checks and this publication. It takes h.mu, as this does,
	// and fences only references already in the index, so recheck here, under the same lock, before any
	// reference of the new binding is installed: a Bind never succeeds for a lease whose parent is denied.
	if err := h.deniedScriptLocked(names, bindings); err != nil {
		h.mu.Unlock()
		return err
	}
	h.revision++
	revision := h.revision
	h.slots, h.bound = bindings, len(refs) != 0
	for _, b := range bindings {
		h.refs[b.ref] = b
	}
	h.mu.Unlock()
	err := h.client.AttachSources(ctx, profile, revision, refs)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.clearProfileLocked() // An uncertain attachment may already have applied.
	}
	if h.retired {
		return credential.ErrSourceRetired
	}
	return err
}

// Start runs create in a real managed CreateClient generation. The returned
// function, if non-nil, is its DestroyClient cleanup (for example CloseIdleConnections).
// A start failure keeps the normal resource-domain classification. Rebind to
// replace a running test generation; a second Start cannot silently skip create.
func (h *Harness) Start(ctx context.Context, create func(context.Context) (func(), error)) error {
	if create == nil {
		return errScript
	}
	if err := h.beginProfile(); err != nil {
		return err
	}
	defer h.changing.Store(false)
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return errors.New("credential test generation already started")
	}
	h.create = create
	h.mu.Unlock()
	_, err := h.controller.StartConnection(ctx, profile)
	err = resourceError(err)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.create = nil
	if h.retired {
		return credential.ErrSourceRetired
	}
	h.started = err == nil
	return err
}

// The resource lane permits authors to write public messages. Keep only the
// reviewed resource class, even when a setup or teardown hook returns private prose.
func resourceError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return resourcev2.NewError(resourcev2.ErrorCode(err), "")
	}
}

// Remove revokes all of this profile's references before publishing its removal
// to the real resource controller. Issuer input references belong to their attempts.
func (h *Harness) Remove(ctx context.Context) error {
	if err := h.beginProfile(); err != nil {
		return err
	}
	defer h.changing.Store(false)
	if err := h.detach(ctx); err != nil {
		return err // The generation, if any, is still registered and still counts as started.
	}
	if err := h.controller.ApplyConnections(ctx, nil); err != nil {
		return resourceError(err)
	}
	h.mu.Lock()
	h.started = false
	h.mu.Unlock()
	return nil
}

// Fence admitted host deliveries as well as new lookups. The real AttachSources
// retires the old callback scope before sending; require its acknowledgement
// before making the profile change visible. Never hold the host lock over it.
func (h *Harness) detach(ctx context.Context) error {
	h.mu.Lock()
	h.clearProfileLocked()
	if !h.bound {
		h.mu.Unlock()
		return nil
	}
	h.revision++
	revision := h.revision
	h.mu.Unlock()
	if err := h.client.AttachSources(ctx, profile, revision, nil); err != nil {
		return err
	}
	h.mu.Lock()
	h.bound = false
	h.mu.Unlock()
	return nil
}

// clearProfileLocked revokes every slot reference. It does not stop the native
// generation, so it leaves the started marker alone: only Bind (after
// StopConnection) and Remove (after the profile is gone) clear it.
func (h *Harness) clearProfileLocked() {
	for _, b := range h.slots {
		h.dropLocked(b.ref, b, revoked())
	}
	h.slots = nil
}

// installInputs creates fresh one-attempt references for inputs which already
// passed admitAttempt. An input is installed as supplied: the SDK's adapter judges
// its type, material, expiry and revocation class when the issuer fetches it, and the
// real RPC scope validates the issuer's declared slot, operation and Get-only authority.
func (h *Harness) installInputs(
	requires []credential.Slot, inputs map[string]credential.Lease,
) ([]credential.SourceRef, func(), error) {
	bindings := make([]*binding, 0, len(inputs))
	refs := make([]credential.SourceRef, 0, len(inputs))
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		i := slices.IndexFunc(requires, func(slot credential.Slot) bool { return slot.Name == name })
		if i < 0 {
			return nil, nil, credential.ErrUnknownSlot
		}
		b, err := h.script(name, requires[i].Accepts, []credential.Lease{inputs[name]}, true)
		if err != nil {
			return nil, nil, err
		}
		b.input = true
		bindings = append(bindings, b)
		refs = append(refs, credential.SourceRef{Slot: name, Ref: []byte(b.ref)})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return nil, nil, credential.ErrSourceRetired
	}
	for _, b := range bindings {
		h.refs[b.ref] = b
	}
	return refs, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, b := range bindings {
			h.dropLocked(b.ref, b, revoked())
		}
	}, nil
}
