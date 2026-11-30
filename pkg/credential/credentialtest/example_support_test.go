package credentialtest_test

import (
	"context"
	"fmt"
	"testing"
)

// exampleT stands in for the *testing.T which an Example function does not
// have, so a godoc example can call Mount. In a real test, pass your own t.
// A failed check panics, which fails the example run.
type exampleT struct {
	testing.TB // Nil: the methods below are all the harness uses.
	ctx        context.Context
	cancel     context.CancelFunc
	cleanups   []func()
}

func newExampleT() *exampleT {
	ctx, cancel := context.WithCancel(context.Background())
	return &exampleT{ctx: ctx, cancel: cancel}
}

func (*exampleT) Helper()                           {}
func (t *exampleT) Context() context.Context        { return t.ctx }
func (t *exampleT) Cleanup(f func())                { t.cleanups = append(t.cleanups, f) }
func (*exampleT) Fatal(args ...any)                 { panic(fmt.Sprint(args...)) }
func (*exampleT) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }
func (*exampleT) Error(args ...any)                 { panic(fmt.Sprint(args...)) }
func (*exampleT) Errorf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

// Close runs the cleanups in reverse order, after canceling the context, as a test does.
func (t *exampleT) Close() {
	t.cancel()
	for i := len(t.cleanups) - 1; i >= 0; i-- {
		t.cleanups[i]()
	}
}
