package lifecycle

import (
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

// dialHost dials a callback of the host. The connection is not closed for being idle: opened again it would be a dial
// outside any bind, which go-plugin's broker can cross with another (arrival).
func dialHost(broker *plugin.GRPCBroker, id uint32) (*grpc.ClientConn, error) {
	return broker.DialWithOptions(id, grpc.WithIdleTimeout(0))
}
