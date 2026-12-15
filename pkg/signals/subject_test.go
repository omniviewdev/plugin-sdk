package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// A frame names a resource as the graph does: its subject goes into the table of a frame, and the rows of the frame
// come back to it. A subject with a part, one without and one that names a connection and no resource all keep what
// they had, and the key of each entry is the key that resourcev2.AddressKey gives its address.
func TestSubjectsRoundTripThroughTheTableAndTheFrame(t *testing.T) {
	subjects := []resourcev2.Subject{
		container("api-1", "main"),
		resource("api-2"),
		clusterWide(),
	}
	b := signals.NewEvents(signals.EventsSpec{})
	numbers := make([]uint32, len(subjects))
	for i, subject := range subjects {
		n, err := b.AddSubject(testPlugin, subject)
		require.NoError(t, err)
		numbers[i] = n
	}
	for i, n := range numbers {
		b.Event(signals.Event{
			Time: int64(100 - i), Severity: severity.Info, Subject: n, ID: "event-" + string(rune('a'+i)),
		})
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil))

	for row := range frame.Rows {
		entry := frame.Meta.Subjects[frame.Fields[eventsSubject].Refs[row]]
		want := subjects[row]
		require.Equal(t, testPlugin, entry.PluginID)
		require.Equal(t, want, entry.Subject, "the subject comes back as it went in")
		require.Equal(t, want.Reference == nil, entry.Subject.IsConnectionWide())
		if want.Reference == nil {
			require.Empty(t, entry.AddressKey, "a connection-wide subject has no address, and so no key")
			continue
		}
		key, keyErr := resourcev2.AddressKey(want.Reference.Address)
		require.NoError(t, keyErr)
		require.Equal(t, key, entry.AddressKey, "the entry carries the key of its address")
	}
	require.Equal(t, container("api-1", "main").Part, frame.Meta.Subjects[0].Subject.Part)
	require.Nil(t, frame.Meta.Subjects[1].Subject.Part)
	require.Nil(t, frame.Meta.Subjects[2].Subject.Reference)
}

// The key is the key of the address alone: two parts of one resource, and two incarnations of it, share one key, and
// are told apart by the entries and not by the key.
func TestTheAddressKeyIsTheKeyOfTheAddressAlone(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	first, err := b.AddSubject(testPlugin, container("api-1", "main"))
	require.NoError(t, err)
	second, err := b.AddSubject(testPlugin, container("api-1", "side"))
	require.NoError(t, err)
	reborn := resource("api-1")
	other := "another"
	reborn.Reference.Incarnation = &other
	third, err := b.AddSubject(testPlugin, reborn)
	require.NoError(t, err)
	b.Event(signals.Event{Time: 1, Severity: severity.Info, Subject: first, ID: "e"})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	require.NotEqual(t, second, third)
	keys := frame.Meta.Subjects
	require.Equal(t, keys[0].AddressKey, keys[1].AddressKey)
	require.Equal(t, keys[0].AddressKey, keys[2].AddressKey)
	require.NoError(t, frame.Validate(nil))
}

// A key that is not the key of the entry's address is refused, which is how a frame that names one resource by the key
// of another is stopped.
func TestAnEntryWithTheKeyOfAnotherAddressIsRefused(t *testing.T) {
	frame := numericFrame(t, 3)
	frame.Meta.Subjects[1].AddressKey = frame.Meta.Subjects[0].AddressKey
	requireRule(t, frame.Validate(nil), signals.RuleAddressKey)
}
