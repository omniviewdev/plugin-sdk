package action

import (
	"errors"
	"strings"
)

const (
	chordMod = 1 << iota
	chordControl
	chordAlt
	chordShift
	chordMeta
)

var (
	errInvalidKeybinding  = errors.New("action keybinding must be a canonical chord")
	errReservedKeybinding = errors.New("action keybinding is reserved by the host")
)

func validateKeybinding(chord string) error {
	if chord == "" {
		return nil
	}
	var modifiers, previous int
	for {
		part, rest, more := strings.Cut(chord, "+")
		if !more {
			break
		}
		var modifier int
		switch part {
		case "Mod":
			modifier = chordMod
		case "Control":
			modifier = chordControl
		case "Alt":
			modifier = chordAlt
		case "Shift":
			modifier = chordShift
		case "Meta":
			modifier = chordMeta
		default:
			return errInvalidKeybinding
		}
		if modifier <= previous {
			return errInvalidKeybinding
		}
		modifiers |= modifier
		previous = modifier
		chord = rest
	}
	if modifiers&chordMod != 0 && modifiers&(chordControl|chordMeta) != 0 || !validChordKey(chord) {
		return errInvalidKeybinding
	}
	if modifiers&chordMod != 0 {
		// Suggestions must not claim a host key on either platform.
		other := modifiers &^ chordMod
		if reservedHostChord(other|chordControl, chord) || reservedHostChord(other|chordMeta, chord) {
			return errReservedKeybinding
		}
	} else if reservedHostChord(modifiers, chord) {
		return errReservedKeybinding
	}
	return nil
}

func validChordKey(key string) bool {
	if len(key) == 1 {
		c := key[0]
		return c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("`-=[]\\;',./", rune(c))
	}
	if len(key) == 2 && key[0] == 'F' && key[1] >= '1' && key[1] <= '9' {
		return true
	}
	if len(key) == 3 && key[0] == 'F' && key[2] >= '0' && key[2] <= '9' {
		return key[1] == '1' || key[1] == '2' && key[2] <= '4'
	}
	switch key {
	case "ArrowDown", "ArrowLeft", "ArrowRight", "ArrowUp", "Backspace", "Delete", "End", "Enter", "Escape", "Home", "Insert", "PageDown", "PageUp", "Plus", "Space", "Tab":
		return true
	}
	return false
}

// These fixed reservations cover the shell chord handlers and native menus.
// The host still checks focus, platform and bindings supplied by users.
func reservedHostChord(modifiers int, key string) bool {
	switch modifiers {
	case 0:
		switch key {
		case "Escape", "Tab", "F6", "Backspace":
			return true
		}
	case chordShift:
		return key == "Tab" || key == "F6"
	case chordControl, chordMeta:
		if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
			return true
		}
		switch key {
		case "Tab", "W", "B", "K", "J", ",", "R", "Plus", "=", "-":
			return true
		case "A", "C", "H", "M", "Q", "V", "X", "Z":
			return modifiers == chordMeta
		}
	case chordControl | chordShift, chordMeta | chordShift:
		switch key {
		case "E", "F", "T", "W":
			return true
		case "Tab", "`", "ArrowLeft", "ArrowRight":
			return modifiers&chordControl != 0
		case "J", "Z":
			return modifiers&chordMeta != 0
		case "[", "]":
			return true
		}
	case chordControl | chordAlt:
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			return true
		}
		switch key {
		case "ArrowLeft", "ArrowRight", "J", "W", ",":
			return true
		}
	case chordControl | chordAlt | chordShift:
		return key == "J" || key == "T"
	case chordAlt | chordMeta:
		switch key {
		case "ArrowDown", "ArrowLeft", "ArrowRight", "ArrowUp", "[", "]", "H":
			return true
		}
	case chordAlt | chordShift | chordMeta:
		return key == "V" || key == "." || key == ","
	}
	return false
}
