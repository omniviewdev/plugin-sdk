package types

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

const (
	// ConnectionDefaultExpiryTime is the default credential validity window for new connections.
	ConnectionDefaultExpiryTime = time.Hour * 24
)

// ConnectionAutoConnectTrigger identifies a host event that may initiate automatic connection.
type ConnectionAutoConnectTrigger string

const (
	// ConnectionAutoConnectTriggerPluginStart requests automatic connection when the plugin starts.
	ConnectionAutoConnectTriggerPluginStart ConnectionAutoConnectTrigger = "PLUGIN_START"
	// ConnectionAutoConnectTriggerConnectionDiscovered requests connection when a profile is discovered.
	ConnectionAutoConnectTriggerConnectionDiscovered ConnectionAutoConnectTrigger = "CONNECTION_DISCOVERED"
)

// ConnectionAutoConnectRetry selects when the host may retry a failed automatic connection.
type ConnectionAutoConnectRetry string

const (
	// ConnectionAutoConnectRetryNone disables automatic retries after failure.
	ConnectionAutoConnectRetryNone ConnectionAutoConnectRetry = "NONE"
	// ConnectionAutoConnectRetryOnChange permits retry after connection configuration changes.
	ConnectionAutoConnectRetryOnChange ConnectionAutoConnectRetry = "ON_CHANGE"
)

// Valid reports whether the trigger names a supported automatic connection event.
func (t ConnectionAutoConnectTrigger) Valid() bool {
	switch t {
	case ConnectionAutoConnectTriggerPluginStart, ConnectionAutoConnectTriggerConnectionDiscovered:
		return true
	default:
		return false
	}
}

// Valid reports whether the retry policy is supported.
func (r ConnectionAutoConnectRetry) Valid() bool {
	switch r {
	case ConnectionAutoConnectRetryNone, ConnectionAutoConnectRetryOnChange:
		return true
	default:
		return false
	}
}

// ConnectionAutoConnect configures host-managed connection triggers and retry behavior.
type ConnectionAutoConnect struct {
	Enabled  bool                           `json:"enabled"`
	Triggers []ConnectionAutoConnectTrigger `json:"triggers"`
	Retry    ConnectionAutoConnectRetry     `json:"retry"`
}

// ConnectionLifecycle holds host-managed lifecycle preferences; nil AutoConnect leaves automatic connection unspecified.
type ConnectionLifecycle struct {
	AutoConnect *ConnectionAutoConnect `json:"auto_connect,omitempty"`
}

// prevent collisions in context values.
type connectionCtxKey struct{}

// ConnectionContext is a distinct connection value type for integrations requiring separate typing.
type ConnectionContext Connection

// Connection holds the current state (and configuration data) for an
// connection target for a plugin (e.g. a Kubernetes cluster, a cloud role, etc)
//
// This will be passed within the PluginContext so that it may be used across all requests,
// and data here not within the sensitiveStore will be exposed to the user in the UI for the
// plugin.
type Connection struct {
	// LastRefresh is the time when the auth context was last refreshed
	// +optional
	LastRefresh time.Time `json:"last_refresh"`

	// Data is an optional map of arbitrary data that can be used to store additional information about the connection,
	// such as credential file locations, etc.
	//
	// This data is exposed to the user in the UI under the settings panel for the namespace. If the data is sensitive,
	// it should be stored in the SensitiveData field.
	// +optional
	Data map[string]any `json:"data"`

	// SensitiveData is an optional map of arbitrary data that can be used to store additional information about the
	// connection. This information is not exposed to the client in the UI, and can be used to store information that is
	// is only necessary within the plugin context, such as credentials necessary to create a client.
	// +optional
	sensitiveData map[string]any `json:"-"`

	// Labels is a map of arbitrary key-value pairs that can be used to store additional information about the connection.
	// Users will likely use and modify these labels to help organize and categorize their connections.
	Labels map[string]any `json:"labels"`

	// Lifecycle contains IDE-managed lifecycle behavior for the connection.
	// This is used by the host to orchestrate behaviors like auto-connect.
	Lifecycle ConnectionLifecycle `json:"lifecycle"`

	// Keys are the keys that identify what the connection reaches: the origin and the certificate authority of the API
	// server of a cluster, the account of a cloud profile. The plugin reads them from its own configuration, without a
	// call to the target, so they are known while the connection is not connected. The keys that the plugin declares in
	// its catalog (Catalog.ConnectionKeys) come in addition, once the connection is connected. The connection holds
	// them, as it holds its other keys: two things that hold one value of an exclusive kind are one thing seen twice.
	//
	// Only core kinds (link.Core) may be listed, at most link.MaxConnectionKeys, each with a value its kind accepts
	// and no two alike. The metadata checks refuse any other, on encode and on decode (link.ValidateConnectionKeys).
	// A plugin sends them only to a host that announced resourcev2.FeatureConnectionKeys; a host that did not is sent
	// the connection without them. The keys are the plugin's, not the host's: a host that overrides a connection does
	// not set them, and the controller gives an override that keeps the client configuration of a native connection
	// the keys of that connection.
	// +optional
	Keys []link.ConnectionKey `json:"keys,omitempty"`

	// SignIn is the ways that the configuration of the connection says it signs in, at most [link.MaxSignIns]. Like
	// Keys, it is read from the plugin's own configuration, holds no secret, is never written by a host and travels
	// only to a host that announced the connection sign-in trait.
	SignIn link.SignIns `budget:"free-when-absent" json:"signIn,omitempty"`

	// FormerIDs are the ids that this same connection had before, at most [MaxFormerIDs], each at most
	// ident.MaxConnectionIDBytes: a plugin that changes how it makes ids says what a connection was called, so that a
	// host keeps what a person set for it. When to state resourcev2.FeatureConnectionFormerIDs, and why a missed id
	// matters, is said there. They are the plugin's: a host never writes them, and they travel only to a host that
	// announced the trait. An effective connection carries those of the native connection with its id, whatever an
	// override changed, and keeps them while that connection is no longer listed.
	//
	// A host is told only that each is text of a bounded size. An id may name the connection itself or be given twice
	// (the SDK's controller leaves both out), may be another connection's present id, and may be claimed by two
	// connections. It is about the ids of the same plugin only, and it may only narrow access, never widen it. A
	// connection that the host added, or an override whose native connection is gone (as after a restart of the
	// plugin), counts as if the trait were not stated. An id may hold control or bidirectional characters: clean it
	// before it is shown.
	// +optional
	FormerIDs FormerIDs `budget:"free-when-absent" json:"formerIds,omitempty"`

	// Target says which system the connection points at, as opaque text of at most [MaxConnectionTargetBytes] bytes of
	// visible ASCII: a digest of the parts of the configuration that choose the system, such as "sha256:..." of a
	// cluster's server address and the public keys of its certificate authority. It never holds a secret and needs no
	// address, but it is treated as the address is: not logged, sent as telemetry, recorded or shown to an agent.
	//
	// The same ID with another Target now reaches another system: a host that sees it change ends the connection and
	// does not connect it again by itself. Empty says that the plugin does not know, and nothing follows from it, so a
	// host compares with the last Target it knew for the connection: one that was unknown in between is still a change.
	//
	// The plugin computes it from its own configuration, without a call to the target, so it is known while the
	// connection is not connected. It changes exactly when the system does: a new credential, user, namespace or
	// display name leaves it as it is. It is the plugin's: a host never writes it, and it travels only to a host that
	// announced resourcev2.FeatureConnectionTarget. An override that keeps the client configuration of a native
	// connection keeps its Target, as it keeps its Keys; one that changes the configuration has none.
	// +optional
	Target string `budget:"free-when-absent" json:"target,omitempty"`

	// UnpromptedSignIn says two things about the configuration of the connection, which a plugin knows together or not
	// at all: which connections use one sign-in, as an opaque key of at most [MaxUnpromptedSignInBytes] bytes of
	// visible ASCII, and that a start of this connection with it asks nobody, in everything the start does: no browser,
	// no program or dialog that prompts, no code to type, no security key to touch, no fingerprint, no keychain or
	// password manager to unlock. A host compares the value only between connections of one plugin. It may then start a
	// connection that was refused for that sign-in once another one with the same key is proven good. Empty says neither.
	//
	// State it only where both are certain from the configuration, read without a call to the target and without
	// running the login. Where a login program could prompt under any condition, leave it empty. Equal keys mean one
	// sign-in: derive it (a digest) from what the sign-in is, never from the name of a connection, and put in it no
	// secret, account or profile name, since a host treats it as it treats Target: not logged, recorded or shown.
	//
	// It is the plugin's: a host never writes it, and it travels only to a host that announced
	// resourcev2.FeatureConnectionUnpromptedSignIn. An override that keeps the client configuration of a native
	// connection keeps it; one that changes the configuration has none.
	// +optional
	UnpromptedSignIn string `budget:"free-when-absent" json:"unpromptedSignIn,omitempty"`

	// ID is the unique identifier for the connection that makes sense to the plugin implementation.
	// +required
	ID string `json:"id"`

	// UID is an autogenerated unique identifier for the connection that the IDE will use to identify and track.
	UID string `json:"uid"`

	// Name is the readable name of the connection. Editable by the user.
	// +required
	Name string `json:"name"`

	// Description is an optional description of the connection. This is primarily for the user to customize
	// the visual representation of the connection.
	// +optional
	Description string `json:"description"`

	// Avatar is an optional image that can be used to represent the connection. This is primarily for the user to customize
	// the visual representation of the connection in the UI.
	// +optional
	Avatar string `json:"avatar"`

	// ExpiryTime is the amount of time before the connection expires.
	// +optional
	ExpiryTime time.Duration `json:"expiry_time"`

	// Client is a client structure that should be populated when the connection is created and used for connections
	Client any
}

// GetSensitiveData returns the shared private map; callers must synchronize concurrent access.
func (c *Connection) GetSensitiveData() map[string]any {
	return c.sensitiveData
}

// SetSensitiveData replaces the private map without copying it; nil remains nil.
func (c *Connection) SetSensitiveData(data map[string]any) {
	c.sensitiveData = data
}

// SetSensitiveDataKey updates the private map, which must already be initialized.
func (c *Connection) SetSensitiveDataKey(key string, value any) {
	c.sensitiveData[key] = value
}

// GetSensitiveDataKey returns a private value and whether its key exists; a nil map has no keys.
func (c *Connection) GetSensitiveDataKey(key string) (any, bool) {
	val, ok := c.sensitiveData[key]
	return val, ok
}

// GetData returns the shared public configuration map without copying it.
func (c *Connection) GetData() map[string]any {
	return c.Data
}

// SetData replaces the public map without copying it; nil remains nil.
func (c *Connection) SetData(data map[string]any) {
	c.Data = data
}

// GetDataKey returns a public value and whether its key exists; a nil map has no keys.
func (c *Connection) GetDataKey(key string) (any, bool) {
	val, ok := c.Data[key]
	return val, ok
}

// SetDataKey updates the public map, which must already be initialized.
func (c *Connection) SetDataKey(key string, value any) {
	c.Data[key] = value
}

// MaxUnpromptedSignInBytes bounds Connection.UnpromptedSignIn.
const MaxUnpromptedSignInBytes = 128

// MaxConnectionTargetBytes bounds Connection.Target.
const MaxConnectionTargetBytes = 128

// IsAuthed returns whether the auth context is authenticated or not.
func (c *Connection) IsAuthed() bool {
	return c.ExpiryTime > 0 && time.Now().Before(c.LastRefresh.Add(c.ExpiryTime))
}

// ConnectionOpts supplies connection metadata and shared maps to NewConnection.
type ConnectionOpts struct {
	// Data is an optional map of arbitrary data that can be used to store additional information about the namespace.
	Data map[string]any

	// SensitiveData is an optional map of arbitrary data that can be used to store additional information about the
	SensitiveData map[string]any

	// Labels is a map of arbitrary key-value pairs that can be used to store additional information about the namespace.
	Labels map[string]any

	// Lifecycle contains IDE-managed lifecycle behavior for the connection.
	Lifecycle ConnectionLifecycle

	// Keys are the keys the connection holds from its configuration: see Connection.Keys. The slice remains shared.
	Keys []link.ConnectionKey

	// ID is the unique identifier for the authorization context that makes sense to the
	ID string

	// UID is an autogenerated unique identifier for the authorization context that the IDE.
	// will use to identify the authorization context.
	UID string

	// Name is the readable name of the namespace.
	Name string

	// Description is an optional description of the namespace. This is primarily for the user to customize
	Description string

	// Avatar is an optional image that can be used to represent the namespace. This is primarily for the user to customize
	Avatar string

	// ExpiryTime is the amount of time before the auth context expires
	ExpiryTime time.Duration
}

// NewConnection requires an ID, supplies missing defaults, and validates lifecycle policies.
// Supplied maps, trigger slices and keys remain shared; the automatic-connection struct is copied.
func NewConnection(opts ConnectionOpts) (*Connection, error) {
	if opts.ID == "" {
		return nil, errors.New("ID is required when creating an authorization context")
	}
	if opts.Name == "" {
		opts.Name = opts.ID
	}
	if opts.UID == "" {
		opts.UID = uuid.New().String()
	}
	if opts.Data == nil {
		opts.Data = make(map[string]any)
	}
	if opts.Labels == nil {
		opts.Labels = make(map[string]any)
	}
	if opts.SensitiveData == nil {
		opts.SensitiveData = make(map[string]any)
	}
	if opts.ExpiryTime == 0 {
		// default to 24 hours
		opts.ExpiryTime = ConnectionDefaultExpiryTime
	}
	if opts.Lifecycle.AutoConnect != nil {
		auto := *opts.Lifecycle.AutoConnect
		if auto.Retry == "" {
			auto.Retry = ConnectionAutoConnectRetryNone
		}
		if !auto.Retry.Valid() {
			return nil, fmt.Errorf("invalid lifecycle auto_connect.retry: %q", auto.Retry)
		}
		for _, trigger := range auto.Triggers {
			if !trigger.Valid() {
				return nil, fmt.Errorf("invalid lifecycle auto_connect.trigger: %q", trigger)
			}
		}
		opts.Lifecycle.AutoConnect = &auto
	}

	return &Connection{
		ID:            opts.ID,
		UID:           opts.UID,
		Name:          opts.Name,
		Description:   opts.Description,
		Avatar:        opts.Avatar,
		Data:          opts.Data,
		sensitiveData: opts.SensitiveData,
		ExpiryTime:    opts.ExpiryTime,
		Labels:        opts.Labels,
		Lifecycle:     opts.Lifecycle,
		Keys:          opts.Keys,
	}, nil
}

// ConnectionFromContext returns the stored pointer, or nil for a nil context or absent connection.
func ConnectionFromContext(ctx context.Context) *Connection {
	if ctx == nil {
		return nil
	}
	if c, ok := ctx.Value(connectionCtxKey{}).(*Connection); ok {
		return c
	}
	return nil
}

// WithConnection stores the connection pointer without copying it or changing its lifecycle.
func WithConnection(ctx context.Context, c *Connection) context.Context {
	return context.WithValue(ctx, connectionCtxKey{}, c)
}

// ConnectionStatusCode classifies connection lifecycle state or a connection-check failure.
type ConnectionStatusCode string

const (
	// ConnectionStatusUnknown indicates that no connection state is known.
	ConnectionStatusUnknown ConnectionStatusCode = "UNKNOWN"
	// ConnectionStatusConnected indicates a registered active connection, not a network-health guarantee.
	ConnectionStatusConnected ConnectionStatusCode = "CONNECTED"
	// ConnectionStatusDisconnected indicates that the connection is not active.
	ConnectionStatusDisconnected ConnectionStatusCode = "DISCONNECTED"
	// ConnectionStatusPending indicates that connection startup is in progress.
	ConnectionStatusPending ConnectionStatusCode = "PENDING"
	// ConnectionStatusFailed indicates that connection startup failed.
	ConnectionStatusFailed ConnectionStatusCode = "FAILED"
	// ConnectionStatusError indicates an unclassified connection error.
	ConnectionStatusError ConnectionStatusCode = "ERROR"
	// ConnectionStatusUnauthorized indicates missing or invalid authentication.
	ConnectionStatusUnauthorized ConnectionStatusCode = "UNAUTHORIZED"
	// ConnectionStatusForbidden indicates that access was denied.
	ConnectionStatusForbidden ConnectionStatusCode = "FORBIDDEN"
	// ConnectionStatusBadRequest indicates invalid connection-check input.
	ConnectionStatusBadRequest ConnectionStatusCode = "BAD_REQUEST"
	// ConnectionStatusNotFound indicates that the requested connection or target was not found.
	ConnectionStatusNotFound ConnectionStatusCode = "NOT_FOUND"
	// ConnectionStatusTimeout indicates that the connection check exceeded its deadline.
	ConnectionStatusTimeout ConnectionStatusCode = "TIMEOUT"
	// ConnectionStatusUnavailable indicates that the connection target is unavailable.
	ConnectionStatusUnavailable ConnectionStatusCode = "UNAVAILABLE"
	// ConnectionStatusRequestEntityTooLarge indicates that the request exceeded the target limit.
	ConnectionStatusRequestEntityTooLarge ConnectionStatusCode = "REQUEST_ENTITY_TOO_LARGE"
)

// ConnectionStatus pairs a connection with its lifecycle or check result and diagnostic details.
type ConnectionStatus struct {
	// Connection is the connection that the status is for.
	Connection *Connection `json:"connection"`
	// StatusCode is the status code of the connection status.
	Status ConnectionStatusCode `json:"status"`
	// Error is the error that occurred when checking the connection status.
	Error string `json:"error"`
	// Message is a human readable message that describes the status.
	Details string `json:"details"`
	// WaitsFor is what a PENDING status waits for, if the plugin says so. Empty is not said.
	WaitsFor ConnectionWait `budget:"free-when-absent" json:"waitsFor,omitempty"`
	// ClientID names the client that the status of a start, a check or a status read speaks of: equal is the same
	// client, different is another one, and empty is not said. It is 1 to 64 of [A-Za-z0-9._-], holds no secret and is
	// derived from none.
	ClientID string `budget:"free-when-absent" json:"clientId,omitempty"`
	// Place is the account or cluster that the client of a CONNECTED status reaches, as Lifecycle.Reached said when this
	// status was made. PlaceState is PlaceReached with a Place, PlaceNotKnown when it could not be read, and empty when
	// the plugin cannot tell. Both travel only to a host that announced resourcev2.FeatureWrites.
	Place      string `budget:"free-when-absent" json:"place,omitempty"`
	PlaceState string `budget:"free-when-absent" json:"placeState,omitempty"`
	// Found is how the SDK carries the name in resourcev2.NewReplaced to a host. A plugin does not set it, and a host
	// reads it with resourcev2.FoundTarget.
	Found string `budget:"free-when-absent" json:"found,omitempty"`
}

const (
	PlaceReached  = "reached"
	PlaceNotKnown = "notKnown"
	// MaxPlaceBytes bounds ConnectionStatus.Place.
	MaxPlaceBytes = 128
)

// ValidPlace reports whether text can be a Place: 1 to MaxPlaceBytes visible ASCII characters, and neither a URL nor
// user:password@, which hold a password.
func ValidPlace(text string) bool {
	for i := range len(text) {
		if text[i] < 0x21 || text[i] > 0x7e {
			return false
		}
	}
	before, _, login := strings.Cut(strings.TrimPrefix(text, "//"), "@")
	if login && strings.Contains(before, ":") && !strings.Contains(before, "/") {
		return false
	}
	return text != "" && len(text) <= MaxPlaceBytes && !strings.Contains(text, "://")
}

// ConnectionWait is what a connection that is PENDING waits for: a code, and never words. The
// set is closed for a plugin and open for a reader: a later release may add one, and what is
// no code of the set is not sent, and read as not said.
type ConnectionWait string

// ConnectionWaitsForLogin is a login that is under way: a program that signs in runs, runs
// again in a while, or waits for a person, as in a browser.
const ConnectionWaitsForLogin ConnectionWait = "LOGIN"

// Known reports whether w is a code of this release.
func (w ConnectionWait) Known() bool { return w == ConnectionWaitsForLogin }

// AllConnectionStatusCodes is a list of all setting types. Necessary for Wails
// to bind the enums.
//
//nolint:gochecknoglobals // this is a necessary for enum binding
var AllConnectionStatusCodes = []struct {
	Value  ConnectionStatusCode
	TSName string
}{
	{ConnectionStatusUnknown, "UNKNOWN"},
	{ConnectionStatusConnected, "CONNECTED"},
	{ConnectionStatusDisconnected, "DISCONNECTED"},
	{ConnectionStatusPending, "PENDING"},
	{ConnectionStatusFailed, "FAILED"},
	{ConnectionStatusError, "ERROR"},
	{ConnectionStatusUnauthorized, "UNAUTHORIZED"},
	{ConnectionStatusForbidden, "FORBIDDEN"},
	{ConnectionStatusBadRequest, "BAD_REQUEST"},
	{ConnectionStatusNotFound, "NOT_FOUND"},
	{ConnectionStatusTimeout, "TIMEOUT"},
	{ConnectionStatusUnavailable, "UNAVAILABLE"},
	{ConnectionStatusRequestEntityTooLarge, "REQUEST_ENTITY_TOO_LARGE"},
}
