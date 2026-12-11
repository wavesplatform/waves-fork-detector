package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"sync"

	"github.com/wavesplatform/gowaves/pkg/logging"
	"github.com/wavesplatform/gowaves/pkg/networking"
	"github.com/wavesplatform/gowaves/pkg/proto"
)

// sendQueueSize is the number of messages that can wait for sending to a peer. The connection is closed
// on overflow of the queue. The queue has to fit the bursts of the loader, which requests every block of a batch
// of about a hundred IDs by a separate message, with a wide margin.
const sendQueueSize = 1000

var errClosedBeforeHandshake = errors.New("connection closed before handshake")

// connection is a connection to a peer over a networking.Session.
//
// It is the networking.Handler of its session: it converts the callbacks of the session into network events
// for Distributor. It also implements peers.Connection, so the rest of the application can send messages to
// the peer and close the connection without touching the session.
//
// The session is owned by the goroutine that executes run, only it closes the session.
type connection struct {
	ctx      context.Context
	remote   netip.AddrPort
	incoming bool
	local    proto.Handshake // Handshake of Fork Detector to send to the peer.
	// replyVersion selects the version of the handshake of Fork Detector by the version of the peer, it is used
	// on incoming connections only.
	replyVersion func(proto.Version) proto.Version
	events       chan<- networkEvent
	logger       *slog.Logger
	ndl          *slog.Logger // Network data logger.

	sendCh    chan []byte
	closeOnce sync.Once
	closed    chan struct{} // Closed by Close to ask the owner to close the session.

	mu          sync.Mutex
	handshake   proto.Handshake // Handshake of the peer, valid if established.
	established bool            // Handshakes were exchanged and connectedEvent was reported.
	cause       error           // The failure that terminated the session, if any.
}

func newConnection(
	ctx context.Context, remote netip.AddrPort, incoming bool, local proto.Handshake,
	replyVersion func(proto.Version) proto.Version, events chan<- networkEvent, logger, ndl *slog.Logger,
) *connection {
	return &connection{
		ctx:          ctx,
		remote:       remote,
		incoming:     incoming,
		local:        local,
		replyVersion: replyVersion,
		events:       events,
		logger:       logger.With(slog.String("peer", remote.String())),
		ndl:          ndl.With(slog.String("peer", remote.String())),
		sendCh:       make(chan []byte, sendQueueSize),
		closed:       make(chan struct{}),
	}
}

// Outgoing reports whether the connection was established by Fork Detector.
func (c *connection) Outgoing() bool {
	return !c.incoming
}

// RemoteAddrPort returns the address of the peer.
func (c *connection) RemoteAddrPort() netip.AddrPort {
	return c.remote
}

// Handshake returns the handshake received from the peer.
func (c *connection) Handshake() proto.Handshake {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.handshake
}

// Close asks to close the connection. It only signals the owner of the session and never blocks, so it is safe
// to call it from any goroutine, including the handlers of the session.
func (c *connection) Close() {
	c.closeOnce.Do(func() { close(c.closed) })
}

// Send puts the message into the send queue of the connection and returns immediately. If the queue is full,
// the peer is too slow, and the connection is closed.
func (c *connection) Send(msg proto.Message) {
	data, err := msg.MarshalBinary()
	if err != nil {
		c.logger.Warn("Failed to marshal message", logging.Error(err))
		return
	}
	select {
	case <-c.closed:
		return
	default:
	}
	select {
	case c.sendCh <- data:
	default:
		c.logger.Warn("Send queue overflow, closing connection")
		c.Close()
	}
}

// run serves the connection over the given session until the connection is closed, then it closes the session.
// It returns an error only if the connection was terminated before the exchange of handshakes. The termination
// of an established connection is reported by disconnectedEvent.
func (c *connection) run(s *networking.Session) error {
	if !c.incoming { // On incoming connection the handshake is sent in reply to the handshake of the peer.
		if err := c.writeHandshake(s); err != nil {
			c.Close()
			return errors.Join(err, s.Close())
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.writeLoop(s)
	}()
	select {
	case <-c.closed:
	case <-c.ctx.Done():
	}
	c.Close()
	clErr := s.Close()
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.established:
		return nil
	case c.cause != nil:
		return c.cause
	case clErr != nil:
		return clErr
	default:
		return errClosedBeforeHandshake
	}
}

func (c *connection) writeLoop(s *networking.Session) {
	for {
		select {
		case <-c.closed:
			return
		case data := <-c.sendCh:
			if c.ndl.Enabled(c.ctx, slog.LevelDebug) {
				c.ndl.Debug("Sending to network", logging.Data(data))
			}
			if _, err := s.Write(data); err != nil {
				c.logger.Debug("Failed to send message", logging.Error(err))
				c.Close()
				return
			}
		}
	}
}

// writeHandshake sends the handshake of Fork Detector as a single write.
func (c *connection) writeHandshake(w io.Writer) error {
	buf := new(bytes.Buffer)
	if _, err := c.local.WriteTo(buf); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// emit reports the event to Distributor. It gives up only on cancellation of the context.
func (c *connection) emit(e networkEvent) {
	select {
	case c.events <- e:
	case <-c.ctx.Done():
	}
}

func (c *connection) OnHandshake(w networking.EndpointWriter, h networking.Handshake) {
	hs, ok := h.(*proto.Handshake)
	if !ok {
		c.logger.Warn("Unexpected type of handshake")
		c.Close()
		return
	}
	if c.incoming {
		// The version of the reply is selected by the version of the peer to be acceptable for it.
		c.local.Version = c.replyVersion(hs.Version)
		if err := c.writeHandshake(w); err != nil {
			c.logger.Debug("Failed to send handshake", logging.Error(err))
			c.Close()
			return
		}
	}
	c.mu.Lock()
	c.handshake = *hs
	c.established = true
	c.mu.Unlock()
	c.emit(connectedEvent{conn: c})
}

func (c *connection) OnHandshakeFailed(networking.EndpointWriter, networking.Handshake) {
	c.logger.Debug("Handshake rejected")
}

func (c *connection) OnReceive(_ networking.EndpointWriter, r io.Reader) {
	// The reader is valid only inside this function, so the message is copied out of it.
	data, err := io.ReadAll(r)
	if err != nil {
		c.logger.Debug("Failed to read message", logging.Error(err))
		c.Close()
		return
	}
	if c.ndl.Enabled(c.ctx, slog.LevelDebug) {
		c.ndl.Debug("Receiving from network", logging.Data(data))
	}
	msg, err := proto.UnmarshalMessage(data)
	if err != nil {
		c.logger.Debug("Failed to unmarshal message", logging.Error(err))
		c.Close()
		return
	}
	c.emit(messageEvent{conn: c, message: msg})
}

func (c *connection) OnClose(networking.EndpointWriter) {
	c.finish(nil)
}

func (c *connection) OnFailure(_ networking.EndpointWriter, err error) {
	c.finish(err)
}

// finish handles the end of the session.
func (c *connection) finish(err error) {
	c.mu.Lock()
	c.cause = err
	established := c.established
	c.mu.Unlock()
	if established {
		c.emit(disconnectedEvent{conn: c, err: err})
	}
	c.Close() // The session is over, let the owner release it.
}
