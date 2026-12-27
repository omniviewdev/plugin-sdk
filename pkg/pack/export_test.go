package pack

import "github.com/omniviewdev/plugin-sdk/internal/childproc"

// CheckDataOnly is the rule of the members of a plugin of data only.
var CheckDataOnly = checkDataOnly //nolint:gochecknoglobals // A test's name for it.

// Isolate and FindModule are the process isolation of a describe run and the question pack asks the Go command.
//
//nolint:gochecknoglobals // A test's names for them.
var (
	Isolate    = childproc.Isolate
	FindModule = findModule
)

// BinaryName is the name that a binary of the platform has in the folder of binaries.
var BinaryName = binaryName //nolint:gochecknoglobals // A test's name for it.

// WithBuildInfo gives Verify the build info of a binary in place of what is in its bytes.
func WithBuildInfo(opts VerifyOptions, tools Tools) VerifyOptions {
	opts.buildInfo = tools.BuildInfo
	return opts
}

// WithLimits lowers the bounds of an archive, which a test could otherwise reach only with gigabytes.
func WithLimits(opts VerifyOptions, bytes int64, entries int) VerifyOptions {
	opts.limits = archiveLimits{bytes: bytes, entries: entries}
	return opts
}

// Tools are what Build takes from outside itself.
type Tools = tools

// WithTools gives opts other tools than the machine's.
func WithTools(opts Options, with Tools) Options {
	opts.tools = with
	return opts
}

// SetLink replaces the hard link that Write makes, and returns what puts it back.
func SetLink(link func(from, to string) error) func() {
	earlier := hardLink
	hardLink = link
	return func() { hardLink = earlier }
}
