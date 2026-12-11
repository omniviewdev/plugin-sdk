// Package audit provides optional, typed finite evidence reads for managed plugins.
package audit

import (
	"context"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/auditwire"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	pb "github.com/omniviewdev/plugin-sdk/proto/audit/v1"
)

const (
	Capability = string(types.CapabilityAuditEvidence)
	Major      = 1
	RPCTimeout = 5 * time.Second

	MaxRequestBytes     = auditwire.MaxRequestBytes
	MaxDescriptionBytes = auditwire.MaxDescriptionBytes
	MaxPageBytes        = auditwire.MaxPageBytes
	MaxRows             = auditwire.MaxRows
	MaxCursorBytes      = auditwire.MaxCursorBytes
	MaxIdentifierBytes  = auditwire.MaxIdentifierBytes
	MaxProjectionBytes  = auditwire.MaxTextBytes
	MaxRangeSeconds     = 366 * 24 * 60 * 60
)

// Provider serves one named, locally configured profile per call. Describe
// must not open sources or enumerate remote tenants. Query must pin and
// validate the exact profile, revision, scope and snapshot before reading.
// Requests are borrowed and must not be modified or retained. Providers close
// all per-call handles before returning and honor context cancellation.
// Native continuation positions grant no permission and must expire when the
// provider cannot prove stable membership and ordering for that same query.
type Provider interface {
	Describe(context.Context, *DescribeRequest) (*Description, error)
	Query(context.Context, *QueryRequest, *PageWriter) error
}

type (
	DescribeRequest        = pb.DescribeRequest
	ProfileSelector        = pb.ProfileSelector
	Description            = pb.Description
	Source                 = pb.Source
	ProfileReceipt         = pb.ProfileReceipt
	Mode                   = pb.Mode
	MatchPrecision         = pb.MatchPrecision
	Scope                  = pb.Scope
	Window                 = pb.Window
	ResourceRef            = pb.ResourceRef
	ActorRef               = pb.ActorRef
	ActorRole              = pb.ActorRole
	LiteralSelector        = pb.LiteralSelector
	QueryRequest           = pb.QueryRequest
	QueryRequest_Resource  = pb.QueryRequest_Resource
	QueryRequest_Actor     = pb.QueryRequest_Actor
	QueryRequest_Literal   = pb.QueryRequest_Literal
	TimePrecision          = pb.TimePrecision
	Phase                  = pb.Phase
	Outcome                = pb.Outcome
	Locator                = pb.Locator
	Evidence               = pb.Evidence
	GapReason              = pb.GapReason
	Gap                    = pb.Gap
	Coverage               = pb.Coverage
	Page                   = pb.Page
)

const (
	Mode_RESOURCE      = pb.Mode_RESOURCE
	Mode_ACTOR_REF     = pb.Mode_ACTOR_REF
	Mode_LITERAL_EXACT = pb.Mode_LITERAL_EXACT

	MatchPrecision_ADDRESS     = pb.MatchPrecision_ADDRESS
	MatchPrecision_INCARNATION = pb.MatchPrecision_INCARNATION

	ActorRole_INITIATING    = pb.ActorRole_INITIATING
	ActorRole_AUTHENTICATED = pb.ActorRole_AUTHENTICATED
	ActorRole_EFFECTIVE     = pb.ActorRole_EFFECTIVE

	TimePrecision_NANOSECOND  = pb.TimePrecision_NANOSECOND
	TimePrecision_MICROSECOND = pb.TimePrecision_MICROSECOND
	TimePrecision_MILLISECOND = pb.TimePrecision_MILLISECOND
	TimePrecision_SECOND      = pb.TimePrecision_SECOND

	Phase_ATTEMPT      = pb.Phase_ATTEMPT
	Phase_DECISION     = pb.Phase_DECISION
	Phase_COMPLETION   = pb.Phase_COMPLETION
	Phase_UNCLASSIFIED = pb.Phase_UNCLASSIFIED

	Outcome_UNKNOWN   = pb.Outcome_UNKNOWN
	Outcome_ALLOWED   = pb.Outcome_ALLOWED
	Outcome_DENIED    = pb.Outcome_DENIED
	Outcome_SUCCEEDED = pb.Outcome_SUCCEEDED
	Outcome_FAILED    = pb.Outcome_FAILED

	GapReason_UNKNOWN              = pb.GapReason_GAP_REASON_UNKNOWN
	GapReason_RETENTION            = pb.GapReason_RETENTION
	GapReason_SOURCE_FILTER        = pb.GapReason_SOURCE_FILTER
	GapReason_INCOMPLETE_ARCHIVE   = pb.GapReason_INCOMPLETE_ARCHIVE
	GapReason_MISSING_MATCH_FIELDS = pb.GapReason_MISSING_MATCH_FIELDS
	GapReason_QUERY_BUDGET         = pb.GapReason_QUERY_BUDGET
)
