// Package log is a minimal stub of github.com/omniviewdev/plugin-sdk/log for analyzer tests.
package log

import "context"

type Field struct {
	Key   string
	Value any
}

func String(k, v string) Field { return Field{Key: k, Value: v} }
func Error(err error) Field    { return Field{Key: "error", Value: err} }

type Logger interface {
	Named(name string) Logger
	Debug(ctx context.Context, msg string, fields ...Field)
	Warn(ctx context.Context, msg string, fields ...Field)
	Error(ctx context.Context, msg string, fields ...Field)
	Debugw(ctx context.Context, msg string, kv ...any)
	Warnw(ctx context.Context, msg string, kv ...any)
	Errorw(ctx context.Context, msg string, kv ...any)
}

func Default() Logger { return nil }
