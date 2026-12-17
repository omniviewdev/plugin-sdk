// Package zap is a minimal stub of go.uber.org/zap for analyzer tests.
package zap

type Field struct{}

type Logger struct{}

type SugaredLogger struct{}

func L() *Logger        { return &Logger{} }
func S() *SugaredLogger { return &SugaredLogger{} }

func Error(err error) Field                { return Field{} }
func NamedError(k string, err error) Field { return Field{} }
func String(k, v string) Field             { return Field{} }

func (l *Logger) Named(n string) *Logger               { return l }
func (l *Logger) With(f ...Field) *Logger              { return l }
func (l *Logger) Debug(msg string, f ...Field)         {}
func (l *Logger) Info(msg string, f ...Field)          {}
func (l *Logger) Warn(msg string, f ...Field)          {}
func (l *Logger) Error(msg string, f ...Field)         {}
func (l *Logger) Sugar() *SugaredLogger                { return &SugaredLogger{} }
func (s *SugaredLogger) Named(n string) *SugaredLogger { return s }
func (s *SugaredLogger) With(a ...interface{}) *SugaredLogger {
	return s
}
func (s *SugaredLogger) Debugw(msg string, kv ...interface{})    {}
func (s *SugaredLogger) Infow(msg string, kv ...interface{})     {}
func (s *SugaredLogger) Warnw(msg string, kv ...interface{})     {}
func (s *SugaredLogger) Errorw(msg string, kv ...interface{})    {}
func (s *SugaredLogger) Errorf(tmpl string, args ...interface{}) {}
