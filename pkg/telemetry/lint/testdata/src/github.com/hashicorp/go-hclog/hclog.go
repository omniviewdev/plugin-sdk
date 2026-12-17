// Package hclog is a minimal stub of github.com/hashicorp/go-hclog for analyzer tests.
package hclog

type Logger interface {
	Debug(msg string, args ...interface{})
	Info(msg string, args ...interface{})
	Warn(msg string, args ...interface{})
	Error(msg string, args ...interface{})
	Named(name string) Logger
}
