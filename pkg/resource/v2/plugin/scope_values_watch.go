package plugin

import (
	"context"
	"errors"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

var _ resourcev2.ScopeValuesWatcher = (*Client)(nil)

// WatchScopeValues declares the host half of the scope value watch. It has no
// behaviour yet: the tests that pin it fail until the transport lands.
func (c *Client) WatchScopeValues(context.Context, resourcev2.AccessRoute, string, func()) error {
	return errors.New("scope value watch is not implemented")
}
