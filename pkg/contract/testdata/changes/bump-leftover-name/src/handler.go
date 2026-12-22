package handler

import "fixture/contract"

// DecodeV1 and the type below are what the old wire left behind.
func DecodeV1() uint32 { return contract.ExecSessionWire }

type sessionv1 struct{}
