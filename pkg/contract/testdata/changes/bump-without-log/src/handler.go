package handler

import "fixture/contract"

// Version is the one wire of the exec session.
func Version() uint32 { return contract.ExecSessionWire }
