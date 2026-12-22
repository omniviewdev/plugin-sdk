package handler

import "fixture/contract"

// Serve reads the wire of the exec session.
func Serve() uint32 { return contract.ExecSessionWire }
