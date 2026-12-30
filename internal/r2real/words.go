package main

import (
	"strings"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// words is what a person reads of a create. It is the host's table: no page and no plugin words an outcome.
func words(outcome resourcev2.Outcome, effect resourcev2.Effect, usable bool, reason string) string {
	end := outcome
	if outcome != resourcev2.Refused {
		end, effect = resourcev2.LegalEnd(outcome, effect)
	}
	var said string
	switch {
	case end == resourcev2.Refused:
		said = "Not created"
	case end == resourcev2.Succeeded && effect == resourcev2.EffectNone:
		said = "It was there already"
	case end == resourcev2.Succeeded && usable:
		said = "Created, ready"
	case end == resourcev2.Succeeded:
		said = "Created"
	case end == resourcev2.Failed:
		said = map[resourcev2.Effect]string{
			resourcev2.EffectNone: "Failed. Nothing was created", resourcev2.EffectSome: "Failed. Part of it was created",
			resourcev2.EffectAll: "Failed, but it was created", resourcev2.EffectUnknown: "Failed. Not known what was created",
		}[effect]
	case effect == resourcev2.EffectAll:
		said = "Created. Not known how it ended"
	case effect == resourcev2.EffectSome:
		said = "Part of it was created. Not known how it ended"
	default:
		said = "Not known if it was created"
	}
	if reason != "" {
		said += ": " + strings.TrimSuffix(reason, ".")
	}
	return said
}

// wordsOpen is what a person reads while a create goes on. since is when the backend was last heard.
func wordsOpen(paused string, waits []string, since string) string {
	switch paused {
	case "":
		if len(waits) > 0 {
			return "Creating. Waiting: " + strings.Join(waits, ", ")
		}
		return "Creating"
	case resourcev2.PausedSignIn:
		return "Sign in to see how it stands"
	case resourcev2.PausedNotAllowed:
		return "No permission to look. It can still go on"
	case resourcev2.PausedAnotherPlace:
		return "The connection now reaches another account. Not checked"
	case resourcev2.PausedNotConnected:
		return "Not connected. It can still go on"
	case resourcev2.PausedUnreadable:
		return "This version of the plugin cannot read it"
	case "restart", looking:
		return "Checking"
	}
	return "No contact since " + since + ". It can still go on"
}

// wordsPlace is the line of the question about the account.
// The second answer says whether the question may be asked.
func wordsPlace(status types.ConnectionStatus) (string, bool) {
	switch status.PlaceState {
	case types.PlaceReached:
		return "", true // The question names the connection, and its place is held to.
	case types.PlaceNotKnown:
		return "Could not check which account this is", false
	}
	return "This plugin does not say which account this is", true
}
