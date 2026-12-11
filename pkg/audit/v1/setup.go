package audit

import (
	"context"
	"path/filepath"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/auditwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/audit/v1"
)

// SetupProvider optionally materializes a declared connector from a native
// file choice and admitted scope. Do not persist settings, grant access,
// retain the request, or return credential contents. Recheck source access,
// identity and the active owner before returning a patch.
type SetupProvider interface {
	Materialize(context.Context, *MaterializeRequest) (*Materialization, error)
}

type (
	SetupConnector         = pb.SetupConnector
	SetupFileKind          = pb.SetupFileKind
	SetupOverrideKind      = pb.SetupOverrideKind
	SetupOverrideSpec      = pb.SetupOverrideSpec
	MaterializeRequest     = pb.MaterializeRequest
	Materialization        = pb.Materialization
	SetupOverride          = pb.SetupOverride
	SetupOverride_Toggle   = pb.SetupOverride_Toggle
	SetupOverride_Text     = pb.SetupOverride_Text
	SetupOverride_TextList = pb.SetupOverride_TextList
	SetupTextList          = pb.SetupTextList
)

const (
	SetupFileKind_AUDIT_LOG       = pb.SetupFileKind_AUDIT_LOG
	SetupFileKind_API_CREDENTIAL = pb.SetupFileKind_API_CREDENTIAL

	SetupOverrideKind_TOGGLE          = pb.SetupOverrideKind_TOGGLE
	SetupOverrideKind_TEXT            = pb.SetupOverrideKind_TEXT
	SetupOverrideKind_TEXT_LIST       = pb.SetupOverrideKind_TEXT_LIST
	SetupOverrideKind_SELECTED_FILE   = pb.SetupOverrideKind_SELECTED_FILE
	SetupOverrideKind_SELECTED_PARENT = pb.SetupOverrideKind_SELECTED_PARENT
	SetupOverrideKind_SELECTED_NAME   = pb.SetupOverrideKind_SELECTED_NAME
)

// Materialize probes a connector from the current native inventory. Supply only
// the route/profile and scope admitted by the host, and a native-selected file.
// The resulting patch is for native connection overrides only: never expose it
// to a renderer. The caller still owns opt-in, lifecycle fences and persistence.
func (c *Client) Materialize(ctx context.Context, r *MaterializeRequest, connector *SetupConnector) (map[string]any, error) {
	if err := validateMaterializeRequest(r); err != nil {
		return nil, err
	}
	if connector == nil {
		return nil, ErrUnsupported
	}
	if connector.Id != r.ConnectorId || !validSetupConnector(connector) || !knownFields(connector.ProtoReflect()) {
		return nil, ErrInvalidRequest
	}
	ctx, cancel := evidenceContext(ctx)
	defer cancel()
	codec := &responseCodec{CodecV2: encoding.GetCodecV2("proto"), limit: auditwire.MaxMaterializationBytes}
	m, err := c.setup.Materialize(ctx, r, grpc.PerRPCCredentials(transportOnly{}), grpc.MaxCallSendMsgSize(MaxRequestBytes),
		grpc.MaxCallRecvMsgSize(auditwire.MaxMaterializationBytes), grpc.ForceCodecV2(codec))
	if codec.invalid {
		return nil, ErrInvalidEvidence
	}
	if status.Code(err) == codes.Unimplemented {
		return nil, ErrUnsupported
	}
	if err != nil {
		return nil, safeRPCError(err)
	}
	if err := validateMaterialization(connector, "", m); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, safeRPCError(err)
	}
	return overrideValues(r.FilePath, connector, m), nil
}

func (s *server) Materialize(ctx context.Context, r *MaterializeRequest) (*Materialization, error) {
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer func() { <-s.active }()
	if err := validateMaterializeRequest(r); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RPCTimeout)
	defer cancel()
	inventory := &DescribeRequest{SupportedMajors: []uint32{Major}}
	d, err := s.provider.Describe(ctx, inventory)
	if ctx.Err() != nil {
		return nil, safeRPCError(ctx.Err())
	}
	if err != nil {
		return nil, safeRPCError(err)
	}
	if err := validateDescription(inventory, d); err != nil {
		return nil, err
	}
	for _, source := range d.Sources {
		if source.Id != r.SourceId {
			continue
		}
		for _, connector := range source.SetupConnectors {
			if connector.Id != r.ConnectorId {
				continue
			}
			m, err := s.provider.(SetupProvider).Materialize(ctx, r)
			if ctx.Err() != nil {
				return nil, safeRPCError(ctx.Err())
			}
			if err != nil {
				return nil, safeRPCError(err)
			}
			if err := validateMaterialization(connector, source.SetupEnabledKey, m); err != nil {
				return nil, err
			}
			return m, nil
		}
		break
	}
	return nil, ErrUnsupported
}

func validateMaterializeRequest(r *MaterializeRequest) error {
	if r == nil || !identifier(r.SourceId) || !identifier(r.ConnectorId) || !identifier(r.ConnectionId) || !identifier(r.ProfileId) ||
		!scope(r.Scope) || !optionalText(r.FilePath, auditwire.MaxFilePathBytes) || !filepath.IsAbs(r.FilePath) ||
		filepath.Clean(r.FilePath) != r.FilePath || filepath.Dir(r.FilePath) == r.FilePath ||
		!knownFields(r.ProtoReflect()) || proto.Size(r) > MaxRequestBytes {
		return ErrInvalidRequest
	}
	return nil
}

func validSetupInventory(sources []*Source) bool {
	var enabledKeys map[string]*Source
	for _, source := range sources {
		if len(source.SetupConnectors) == 0 {
			if source.SetupEnabledKey != "" {
				return false
			}
			continue
		}
		if !settingKey(source.SetupEnabledKey) || len(source.SetupConnectors) > auditwire.MaxSetupConnectors || enabledKeys[source.SetupEnabledKey] != nil {
			return false
		}
		if enabledKeys == nil {
			enabledKeys = make(map[string]*Source)
		}
		enabledKeys[source.SetupEnabledKey] = source
	}
	for _, source := range sources {
		for i, connector := range source.SetupConnectors {
			if !validSetupConnector(connector) || overrideKind(connector.OverrideSpecs, source.SetupEnabledKey) != SetupOverrideKind_TOGGLE {
				return false
			}
			for _, previous := range source.SetupConnectors[:i] {
				if previous.Id == connector.Id {
					return false
				}
			}
			for _, spec := range connector.OverrideSpecs {
				if owner := enabledKeys[spec.Key]; owner != nil && owner != source {
					return false
				}
			}
		}
	}
	return true
}

func validSetupConnector(c *SetupConnector) bool {
	if c == nil || !identifier(c.Id) || !display(c.Label) || (c.FileKind != SetupFileKind_AUDIT_LOG && c.FileKind != SetupFileKind_API_CREDENTIAL) ||
		len(c.OverrideSpecs) == 0 || len(c.OverrideSpecs) > auditwire.MaxSetupOverrides {
		return false
	}
	for i, spec := range c.OverrideSpecs {
		if spec == nil || !settingKey(spec.Key) || spec.Kind < SetupOverrideKind_TOGGLE || spec.Kind > SetupOverrideKind_SELECTED_NAME ||
			overrideKind(c.OverrideSpecs[:i], spec.Key) != 0 {
			return false
		}
	}
	return true
}

func settingKey(s string) bool {
	return s != "" && len(s) <= MaxIdentifierBytes && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-')
	})
}

func overrideKind(specs []*SetupOverrideSpec, key string) SetupOverrideKind {
	for _, spec := range specs {
		if spec.Key == key {
			return spec.Kind
		}
	}
	return 0
}

func validateMaterialization(c *SetupConnector, enabledKey string, m *Materialization) error {
	expected := 0
	for _, spec := range c.OverrideSpecs {
		if spec.Kind <= SetupOverrideKind_TEXT_LIST {
			expected++
		}
	}
	if m == nil || len(m.Overrides) != expected {
		return ErrInvalidEvidence
	}
	for i, override := range m.Overrides {
		if override == nil || !validOverride(override, overrideKind(c.OverrideSpecs, override.Key)) ||
			override.Key == enabledKey && !override.GetToggle() {
			return ErrInvalidEvidence
		}
		for _, previous := range m.Overrides[:i] {
			if previous.Key == override.Key {
				return ErrInvalidEvidence
			}
		}
	}
	if !knownFields(m.ProtoReflect()) || proto.Size(m) > auditwire.MaxMaterializationBytes {
		return ErrInvalidEvidence
	}
	return nil
}

func validOverride(override *SetupOverride, kind SetupOverrideKind) bool {
	switch value := override.Value.(type) {
	case *SetupOverride_Toggle:
		return kind == SetupOverrideKind_TOGGLE && value != nil
	case *SetupOverride_Text:
		return kind == SetupOverrideKind_TEXT && value != nil && optionalText(value.Text, MaxProjectionBytes)
	case *SetupOverride_TextList:
		if kind != SetupOverrideKind_TEXT_LIST || value == nil || value.TextList == nil || len(value.TextList.TextValues) > auditwire.MaxScopeValues {
			return false
		}
		for _, item := range value.TextList.TextValues {
			if !display(item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func overrideValues(path string, c *SetupConnector, m *Materialization) map[string]any {
	values := make(map[string]any, len(c.OverrideSpecs))
	for _, spec := range c.OverrideSpecs {
		switch spec.Kind {
		case SetupOverrideKind_SELECTED_FILE:
			values[spec.Key] = path
		case SetupOverrideKind_SELECTED_PARENT:
			values[spec.Key] = filepath.Dir(path)
		case SetupOverrideKind_SELECTED_NAME:
			values[spec.Key] = filepath.Base(path)
		}
	}
	for _, override := range m.Overrides {
		switch value := override.Value.(type) {
		case *SetupOverride_Toggle:
			values[override.Key] = value.Toggle
		case *SetupOverride_Text:
			values[override.Key] = value.Text
		case *SetupOverride_TextList:
			list := value.TextList.TextValues
			if list == nil {
				list = []string{}
			}
			values[override.Key] = list
		}
	}
	return values
}
