package codegen

// ValueIdent exposes valueIdent to the external tests.
func ValueIdent(v string) string { return valueIdent(v) }

// Ident exposes ident to the external tests.
func Ident(name string) string { return ident(name) }
