package exec

import (
	"io"
	"os"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	execpb "github.com/omniviewdev/plugin-sdk/proto/v1/exec"
)

// PluginOpts contains the options for the exec plugin.
type PluginOpts struct {
	Handlers []Handler `json:"handlers"`
}

// Handler handles running commands and creating sessions for a resource.
type Handler struct {
	Plugin         string                  `json:"plugin"`
	Resource       string                  `json:"resource"`
	TargetBuilder  sdkaction.TargetBuilder `json:"target_builder"`
	DefaultCommand []string                `json:"default_command"`
	TTYHandler     TTYHandlerFunc          `json:"-"`
	CommandHandler CommandHandler          `json:"-"`
	// NativeCommandHandler optionally plans a fresh process without a TTY callback.
	NativeCommandHandler NativeCommandHandler `json:"-"`
	// SupportsNativeCommand advertises planning support in remote metadata.
	// Local support is determined by NativeCommandHandler, not this flag.
	SupportsNativeCommand bool `json:"supports_native_command"`
	// HandlesResize: if true, resize events are sent through the channel
	// instead of via terminal.Resize().
	HandlesResize bool `json:"-"`
}

// ToProto exports handler metadata without serializing executable callbacks.
func (h Handler) ToProto() *execpb.ExecHandler {
	return &execpb.ExecHandler{
		Plugin:                h.Plugin,
		Resource:              h.Resource,
		TargetBuilder:         h.TargetBuilder.ToProto(),
		DefaultCommand:        h.DefaultCommand,
		SupportsNativeCommand: h.NativeCommandHandler != nil || h.SupportsNativeCommand,
	}
}

// HandlerFromProto decodes metadata only; nil yields a zero-value handler.
func HandlerFromProto(p *execpb.ExecHandler) Handler {
	if p == nil {
		return Handler{}
	}
	return Handler{
		Plugin:                p.GetPlugin(),
		Resource:              p.GetResource(),
		TargetBuilder:         sdkaction.TargetBuilderFromProto(p.GetTargetBuilder()),
		DefaultCommand:        p.GetDefaultCommand(),
		SupportsNativeCommand: p.GetSupportsNativeCommand(),
	}
}

// ID returns the plugin/resource routing key.
func (h Handler) ID() string {
	return h.Plugin + "/" + h.Resource
}

// String returns the handler's routing key.
func (h Handler) String() string {
	return h.ID()
}

// ---------------------------------------------------------------------------
// Handler function types
// ---------------------------------------------------------------------------

// TTYHandlerFunc is the expected signature for a function that creates a new
// session with a TTY. It is passed the TTY file descriptor, a stop channel
// for signalling errors, and a receive-only resize channel.
//
// The manager closes tty when the session ends, which interrupts a pending
// Read or Write on it. Calling tty.Fd() switches the TTY to blocking mode;
// after that, the close waits for a pending Read to return.
//
// Renamed from TTYHandler to avoid confusion with the Handler struct.
type TTYHandlerFunc func(
	ctx *types.PluginContext,
	opts SessionOptions,
	tty *os.File,
	stopCh chan error,
	resize <-chan SessionResizeInput,
) error

// CommandHandler is the expected signature for a non-TTY handler. It should
// immediately return its standard output and error readers.
type CommandHandler func(
	ctx *types.PluginContext,
	opts SessionOptions,
) (stdout io.Reader, stderr io.Reader, err error)

// SessionHandler is the expected signature for a function that creates a new
// session, returning the standard input, output, and error streams which will
// be multiplexed to the client.
type SessionHandler func(
	ctx *types.PluginContext,
	opts SessionOptions,
) (stdin io.Writer, stdout io.Reader, stderr io.Reader, err error)
