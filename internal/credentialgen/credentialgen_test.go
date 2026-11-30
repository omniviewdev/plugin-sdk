package credentialgen //nolint:testpackage // A host needs this package's unexported slot method.

import (
	"context"
	"testing"
	"time"
)

type stubProvider struct{}

func (stubProvider) SnapshotCredentialSources(
	context.Context, string,
) func(context.Context, time.Time) context.Context {
	return nil
}
func (stubProvider) RetireCredentialSources(string)       {}
func (stubProvider) CredentialStartError(err error) error { return err }

// stubBinder records through the host it is given: the binder is zero-size and
// carries no state of its own.
type stubBinder struct{}

type stubHost struct {
	Slot[stubBinder]
	provider Provider
	binds    int
}

func (stubBinder) BindCredentials(host any, provider Provider) Publisher {
	h, _ := host.(*stubHost)
	h.provider = provider
	h.binds++
	return func(string, func()) bool { return true }
}

func TestBindUsesTheInstalledHost(t *testing.T) {
	h := &stubHost{}
	if Bind(h, stubProvider{}) != nil || h.binds != 0 {
		t.Fatal("a slot with no installed host reached its binder")
	}
	Install(&h.Slot, h)
	if Bind(h, stubProvider{}) == nil || h.provider != (stubProvider{}) || h.binds != 1 {
		t.Fatal("Bind did not reach the binder with the installed host")
	}
	Bind(h, nil)
	if h.provider != nil || h.binds != 2 {
		t.Fatal("Bind(nil) did not reach the binder")
	}
}

type wrappedHost struct{ *stubHost }

func TestBindReachesTheHostThroughAnEmbeddingWrapper(t *testing.T) {
	inner := &stubHost{}
	Install(&inner.Slot, inner)
	if Bind(&wrappedHost{inner}, stubProvider{}) == nil || inner.binds != 1 {
		t.Fatal("a wrapper embedding the host did not reach the installed host")
	}
}

func TestBindIgnoresValuesWithoutASlot(t *testing.T) {
	if Bind(nil, stubProvider{}) != nil || Bind(struct{}{}, stubProvider{}) != nil {
		t.Fatal("a value without a slot returned a publisher")
	}
}

// sourceStub counts through the provider argument; it is zero-size too.
type sourceStub struct{}

func (sourceStub) BindSources(consumer, provider any) {
	got, _ := provider.(*[]any)
	*got = append(*got, consumer)
}

type stubConsumer struct{ Consumer[sourceStub] }

type wrappedConsumer struct{ *stubConsumer }

func TestBindSourcesHandsTheWholeValueToTheBinder(t *testing.T) {
	inner := &stubConsumer{}
	wrapper := &wrappedConsumer{inner}
	var got []any
	BindSources(inner, &got)
	BindSources(wrapper, &got)
	if len(got) != 2 || got[0] != any(inner) || got[1] != any(wrapper) {
		t.Fatalf("binder received %v, want the registered value itself each time", got)
	}
}

func TestBindSourcesIgnoresNonConsumers(t *testing.T) {
	var got []any
	BindSources(nil, &got)
	BindSources(struct{}{}, &got)
	BindSources(&stubHost{}, &got)
	if len(got) != 0 {
		t.Fatalf("a value without a consumer marker reached a binder: %v", got)
	}
}
