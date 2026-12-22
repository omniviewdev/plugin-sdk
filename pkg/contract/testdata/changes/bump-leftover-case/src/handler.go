package handler

import "fixture/contract"

// Decode still reads the old wire next to the new one: a second decoder.
func Decode(version uint32) string {
	switch version {
	case 1:
		return "legacy"
	case contract.ExecSessionWire:
		return "current"
	}
	return ""
}
