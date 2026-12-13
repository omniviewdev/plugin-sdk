package tools

// ContractVersion identifies the numeric contract in the tools.v3 namespace.
const ContractVersion uint32 = 4

// Safe error codes are a closed vocabulary. Diagnostic strings never cross this boundary.
const (
	ErrorExecutionFailed  = "EXECUTION_FAILED"
	ErrorUnavailable      = "UNAVAILABLE"
	ErrorPermissionDenied = "PERMISSION_DENIED"
	// ErrorOutcomeUnknown means no usable result was observed after dispatch.
	ErrorOutcomeUnknown = "OUTCOME_UNKNOWN"
)

func safeFailure(code string) *Result {
	var text string
	switch code {
	case ErrorOutcomeUnknown:
		text = "Tool execution outcome is unknown."
	case ErrorUnavailable:
		text = "Tool is unavailable."
	case ErrorPermissionDenied:
		text = "Tool operation is not permitted."
	case "GRANT_DENIED":
		text = "Cross-plugin connection access is not permitted."
	case "CONNECTION_NOT_STARTED":
		text = "The owner connection is not started."
	case "OWNER_UNAVAILABLE":
		text = "The connection owner is unavailable."
	case "DELEGATION_NOT_ACTIVE":
		text = "The delegated tool call is not active."
	case "CONFLICT":
		text = "The object changed during the update."
	case "TIMEOUT":
		text = "The operation timed out."
	case "UNSUPPORTED":
		text = "The operation is not supported."
	default:
		code = ErrorExecutionFailed
		text = "Tool execution failed."
	}
	return &Result{IsError: true, ErrorCode: code, Content: []Content{{Text: text}}}
}
