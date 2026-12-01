package logsv2

import (
	"time"

	"github.com/google/uuid"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const (
	// DefaultLimit is the number of sources a session streams at once unless it asks for another.
	DefaultLimit = 20
	// SDKLimitCeiling is the highest limit of a resource that declares no ceiling.
	SDKLimitCeiling = 100
	// MinTailLines is the least a source's share of the tail budget comes to.
	MinTailLines = 50
)

// LogSessionOptions are the options of a session; they are fixed for its life. To change one,
// close the session and open another.
type LogSessionOptions struct {
	// Follow keeps the streams open for the lines that come, and watches the catalog.
	Follow bool
	// TailBudget is the number of last lines wanted for the whole view; each source's share is
	// max(MinTailLines, TailBudget / min(limit, selected sources)) at its first open. Zero means that
	// no limit is set, not that no lines are wanted: a source is opened with OpenRequest.TailLines
	// zero, and what that gives is for its kind to say (a kind that reads a log may send all of it).
	// There is no value yet for no backlog, what kubectl logs --tail=0 gives.
	TailBudget int64
	// SinceTime asks for the lines since a time, one absolute time for the whole session.
	SinceTime *time.Time
	// Previous asks for the previous instance of every source.
	Previous bool
	// ReplayMarkers asks the plugin to flag each source's replay and tell when it has been
	// delivered. Session.ReplayMarkers says whether the plugin accepted.
	ReplayMarkers bool
}

// CreateSessionOptions describe a session to open.
type CreateSessionOptions struct {
	// SessionID is optional: a host-generated UUID that correlates acceptance and cleanup if
	// the reply is lost. It confers no authority and does not make creation idempotent. The output
	// of the session can reach the host on the stream before CreateSession returns, so a host that
	// wants it from the first frame sets the ID and registers it before it calls.
	SessionID string
	// Origins are the resources whose sources the session streams. The manager takes exactly one.
	Origins []SourceOrigin
	// Selection is which sources stream; the zero value selects none (a fixed selection). The
	// default selection is DefaultSelection().
	Selection SourceSelection
	// Limit is how many sources stream at once: zero is DefaultLimit, and a limit above the
	// resource's ceiling is clamped.
	Limit   int32
	Options LogSessionOptions
}

// SessionStatus is the state of a session as a whole. A failed source never changes it. A status
// that a newer plugin sends and this SDK does not know is kept as it came, and the zero value is none.
type SessionStatus int

const (
	// SessionInitializing lasts until every source given a slot at the start has opened,
	// ended, failed or turned pending.
	SessionInitializing SessionStatus = iota + 1
	// SessionActive is a session that is running.
	SessionActive
	// SessionEnded is a session that has ended; its EndCause says why.
	SessionEnded
)

// Session is a snapshot of a session.
type Session struct {
	ID         string
	Origins    []OriginInfo
	Options    LogSessionOptions
	Status     SessionStatus
	EndCause   EndCause
	EndMessage string
	Summary    Summary
	// Sources is the whole catalog while the total is known and at most SnapshotWholeMax sources,
	// otherwise the selected sources: those that hold a slot, then the others in streaming order,
	// at most limit plus SnapshotSelectedExtra. CreateSession and GetSession carry it; ListSessions,
	// which is not paged, leaves it out, and ListSources pages the catalog of a session.
	Sources []SourceInfo
	// ReplayMarkers is true when the plugin accepted the request for replay markers.
	ReplayMarkers bool
	CreatedAt     time.Time
}

// SelectionResult is what UpdateSelection applied.
type SelectionResult struct {
	// Revision is the revision the update produced; a summary with this revision or a later
	// one reflects it.
	Revision uint64
	// Limit is the limit after clamping.
	Limit int32
}

// ResourceInfo describes the logs of one resource kind as GetSupportedResources reports them.
type ResourceInfo struct {
	Resource     string
	Dimensions   []SourceDimension
	LimitCeiling int32
	Options      []LogOption
}

// Validate checks the options without a live connection: canonical metadata, values, bindings.
func (o CreateSessionOptions) Validate() error {
	if o.SessionID != "" {
		if _, err := uuid.Parse(o.SessionID); err != nil {
			return resourceError("INVALID_REQUEST", "Log session ID must be a UUID.")
		}
	}
	if o.Limit < 0 {
		return resourceError("INVALID_REQUEST", "The limit must not be negative.")
	}
	if o.Options.TailBudget < 0 {
		return resourceError("INVALID_REQUEST", "The tail budget must not be negative.")
	}
	metadata := struct {
		Selection SourceSelection
		Options   LogSessionOptions
	}{o.Selection, o.Options}
	if err := resourcev2.ValidateMetadata(metadata); err != nil {
		return err
	}
	if _, err := compileSelection(o.Selection); err != nil {
		return err
	}
	for i := range o.Origins {
		if err := o.Origins[i].validate(); err != nil {
			return err
		}
	}
	return nil
}

// validate checks one origin's canonical metadata and bindings.
func (o SourceOrigin) validate() error {
	metadata := struct {
		ResourceKey, ResourceID string
		Reference               *resourcev2.ResourceReference
		Route                   *resourcev2.AccessRoute
	}{o.ResourceKey, o.ResourceID, o.Reference, o.Route}
	if err := resourcev2.ValidateMetadata(metadata); err != nil {
		return err
	}
	if o.ResourceKey == "" {
		return resourceError("INVALID_REQUEST", "An origin requires a resource key.")
	}
	if o.Reference != nil {
		if err := resourcev2.ValidateAddress(o.Reference.Address); err != nil {
			return err
		}
		if o.Reference.Incarnation != nil && *o.Reference.Incarnation == "" {
			return resourceError("INVALID_REQUEST", "Resource incarnation must not be empty.")
		}
		if o.Route == nil {
			return resourceError("INVALID_REQUEST", "Resource reference requires an explicit route.")
		}
		if o.ResourceKey != o.Reference.Address.Type {
			return resourceError("INVALID_REQUEST", "Resource selector conflicts with reference.")
		}
	}
	if o.Route != nil && o.Route.Connection == "" {
		return resourceError("INVALID_REQUEST", "Resource route requires a connection.")
	}
	if o.ResourceData != nil {
		return resourcev2.ValidateValue(*o.ResourceData)
	}
	return nil
}

// validateRoutes checks that every route of the options names the connection the call came on.
func (o CreateSessionOptions) validateRoutes(ctx *types.PluginContext) error {
	for i := range o.Origins {
		if err := validateRoute(ctx, o.Origins[i]); err != nil {
			return err
		}
	}
	return nil
}

// validateRoute checks that an origin's route names the connection the call came on.
func validateRoute(ctx *types.PluginContext, o SourceOrigin) error {
	if o.Route != nil && (ctx == nil || ctx.Connection == nil || ctx.Connection.ID != o.Route.Connection) {
		return resourceError("INVALID_REQUEST", "Resource route must match trusted connection.")
	}
	return nil
}
