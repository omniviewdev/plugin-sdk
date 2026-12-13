package tools

import (
	"encoding/json"
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

// Content is one text block of a tool result.
type Content struct {
	Text string `json:"text"`
}

// Result is the outcome of a tool call. IsError results expose only reviewed,
// fixed safe presentation; diagnostic content stays local.
type Result struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError"`
	ErrorCode         string          `json:"errorCode,omitempty"`
}

// CallInput invokes a tool against the descriptor previously admitted by the caller.
type CallInput struct {
	Name                     string
	Arguments                json.RawMessage
	Route                    *resourcev2.AccessRoute
	DelegationToken          []byte
	ExpectedDescriptorDigest string // Required; computed with action.DescriptorDigest.
}

// Handler runs one tool call.
type Handler func(ctx *types.PluginContext, arguments json.RawMessage) (*Result, error)

// Tool pairs a descriptor with its handler.
type Tool struct {
	sdkaction.Descriptor

	Handler Handler
}

// TextResult returns a plain text result.
func TextResult(text string) *Result {
	return &Result{Content: []Content{{Text: text}}}
}

// JSONResult returns v as indented JSON text and as structured content.
func JSONResult(v any) (*Result, error) {
	compact, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal tool result: %w", err)
	}
	indented, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal tool result: %w", err)
	}
	return &Result{
		Content:           []Content{{Text: string(indented)}},
		StructuredContent: compact,
	}, nil
}

// ErrorResult creates a local failure. Diagnostic text is removed at dispatch.
func ErrorResult(format string, args ...any) *Result {
	return &Result{
		Content: []Content{{Text: fmt.Sprintf(format, args...)}},
		IsError: true,
	}
}

// toolCatalogBudget counts ListToolsResponse exactly, reserving the contract
// version field and charging the tag and length of each descriptor document.
type toolCatalogBudget int

func newToolCatalogBudget() toolCatalogBudget {
	return toolCatalogBudget(resourcev2.MaxMessageBytes - protowire.SizeTag(2) - protowire.SizeVarint(uint64(ContractVersion)))
}

func (b *toolCatalogBudget) add(size int) error {
	if size > resourcev2.MaxDocumentBytes {
		return fmt.Errorf("tool descriptor bytes: %w", sdkaction.ErrLimit)
	}
	wireBytes := toolCatalogBudget(protowire.SizeTag(1) + protowire.SizeBytes(size))
	if wireBytes > *b {
		return fmt.Errorf("tool catalog bytes: %w", sdkaction.ErrLimit)
	}
	*b -= wireBytes
	return nil
}

func resultToProto(r *Result) *toolspb.CallToolResponse {
	out := &toolspb.CallToolResponse{
		Content:           make([]*toolspb.ToolContent, 0, len(r.Content)),
		StructuredContent: r.StructuredContent,
		IsError:           r.IsError,
		ErrorCode:         r.ErrorCode,
	}
	for _, c := range r.Content {
		out.Content = append(out.Content, &toolspb.ToolContent{
			Kind: &toolspb.ToolContent_Text{Text: c.Text},
		})
	}
	return out
}

func resultFromProto(r *toolspb.CallToolResponse) *Result {
	if r == nil {
		return nil
	}
	if r.IsError {
		// Only the code matters for explicit errors. Ignore all wire content.
		return &Result{IsError: true, ErrorCode: r.ErrorCode}
	}
	out := &Result{
		Content:           make([]Content, 0, len(r.Content)),
		StructuredContent: r.StructuredContent,
		ErrorCode:         r.ErrorCode,
	}
	for _, c := range r.Content {
		text, ok := c.GetKind().(*toolspb.ToolContent_Text)
		if !ok || text == nil {
			return nil
		}
		out.Content = append(out.Content, Content{Text: text.Text})
	}
	return out
}
