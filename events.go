package main

import (
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peers"
)

// eventsQueueSize is the size of the queue of network events between connections and Distributor.
const eventsQueueSize = 100

// networkEvent is an event of a connection reported to Distributor. Events of the same connection are reported
// in the order they happen: connectedEvent first, then messageEvents, and disconnectedEvent is the last one.
type networkEvent interface {
	networkEventMark()
}

// connectedEvent is reported after the successful exchange of handshakes.
type connectedEvent struct {
	conn peers.Connection
}

// messageEvent is reported for every received message.
type messageEvent struct {
	conn    peers.Connection
	message proto.Message
}

// disconnectedEvent is reported when the connection that reported connectedEvent is terminated.
// The err is nil if the connection was closed without a failure.
type disconnectedEvent struct {
	conn peers.Connection
	err  error
}

func (connectedEvent) networkEventMark()    {}
func (messageEvent) networkEventMark()      {}
func (disconnectedEvent) networkEventMark() {}
