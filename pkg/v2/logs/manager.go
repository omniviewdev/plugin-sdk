package logsv2

import (
	"context"
	"errors"
	"sync"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	"github.com/omniviewdev/plugin-sdk/settings"
)

var errNotImplemented = errors.New("not implemented")

// ManagerConfig configures the Manager.
type ManagerConfig struct {
	Logger    logging.Logger
	Settings  settings.Provider
	Resources map[string]LogResource
	Kinds     map[string]SourceKind
	// Clock is optional: nil is the real clock.
	Clock timeutil.Clock
	// Jitter is optional: it spreads a reconnect delay; nil is a random spread of 20% around it.
	Jitter func(time.Duration) time.Duration
}

// Manager runs the log sessions of a plugin process.
type Manager struct {
	mu       sync.RWMutex
	sessions map[string]*session
}

type session struct{ sched *scheduler }

type scheduler struct{}

func (s *scheduler) call(func()) error { return errNotImplemented }

var _ Provider = (*Manager)(nil)

// NewManager checks the configuration and returns a manager.
func NewManager(cfg ManagerConfig) (*Manager, error) { return &Manager{}, nil }

// BindConnectionContextProvider binds sessions to the active source generation.
func (m *Manager) BindConnectionContextProvider(provider resourcev2.ConnectionContextProvider) {}

// GetSupportedResources lists every resource kind with its dimensions, ceiling and options.
func (m *Manager) GetSupportedResources(*types.PluginContext) ([]ResourceInfo, error) {
	return nil, errNotImplemented
}

// CreateSession opens a session.
func (m *Manager) CreateSession(*types.PluginContext, CreateSessionOptions) (*Session, error) {
	return nil, errNotImplemented
}

// UpdateSelection replaces the selection and the limit of a session.
func (m *Manager) UpdateSelection(*types.PluginContext, string, SourceSelection, int32) (SelectionResult, error) {
	return SelectionResult{}, errNotImplemented
}

// ListSources pages the catalog of a session.
func (m *Manager) ListSources(*types.PluginContext, string, ListSourcesRequest) (*SourcePage, error) {
	return nil, errNotImplemented
}

// ListFacetValues pages the values of one dimension of a session's catalog.
func (m *Manager) ListFacetValues(*types.PluginContext, string, FacetValuesRequest) (*FacetValuePage, error) {
	return nil, errNotImplemented
}

// GetSession returns a snapshot of a session.
func (m *Manager) GetSession(*types.PluginContext, string) (*Session, error) {
	return nil, errNotImplemented
}

// ListSessions returns snapshots of every session.
func (m *Manager) ListSessions(*types.PluginContext) ([]*Session, error) {
	return nil, errNotImplemented
}

// CloseSession ends a session.
func (m *Manager) CloseSession(*types.PluginContext, string) error { return errNotImplemented }

// Stream carries the output of every session.
func (m *Manager) Stream(context.Context, <-chan StreamInput) (<-chan StreamOutput, error) {
	return nil, errNotImplemented
}

// Wait stops the manager from taking sessions and blocks until the sessions have finished.
func (m *Manager) Wait() {}

// Close refuses every later session, closes the active ones and waits for them.
func (m *Manager) Close() {}
