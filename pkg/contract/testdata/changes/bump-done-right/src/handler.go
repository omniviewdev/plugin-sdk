package handler

import "fixture/contract"

// Decode reads the one wire of the exec session, and a number that is not it is not read as any other.
func Decode(version uint32) bool {
	switch version {
	case contract.ExecSessionWire:
		return true
	case 7:
		return false
	}
	return false
}

// A name that ends in a digit is not a version of the old major.
func parseV12() {}
