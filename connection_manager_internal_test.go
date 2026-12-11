package main

import (
	"context"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wavesplatform/gowaves/pkg/networking"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peers"
)

const testTimeout = 5 * time.Second

type testVersionProvider struct{}

func (testVersionProvider) SuggestVersion(netip.AddrPort) (proto.Version, error) {
	return proto.NewVersion(1, 5, 0), nil
}

// ReplyVersion mirrors major and minor numbers of the remote version.
func (testVersionProvider) ReplyVersion(remote proto.Version) proto.Version {
	return proto.NewVersion(remote.Major(), remote.Minor(), 0)
}

type testNode struct {
	cm     *ConnectionManager
	events chan networkEvent
}

func newTestNode(t *testing.T, name string, nonce uint32) *testNode {
	events := make(chan networkEvent, eventsQueueSize)
	discard := slog.New(slog.DiscardHandler)
	cm, err := NewConnectionManager(proto.TestNetScheme, name, nonce, proto.TCPAddr{}, testVersionProvider{}, events,
		discard, slog.DiscardHandler, discard)
	require.NoError(t, err)
	return &testNode{cm: cm, events: events}
}

func (n *testNode) nextEvent(t *testing.T) networkEvent {
	select {
	case e := <-n.events:
		return e
	case <-time.After(testTimeout):
		require.FailNow(t, "timeout waiting for network event")
		return nil
	}
}

func (n *testNode) connected(t *testing.T) peers.Connection {
	e, ok := n.nextEvent(t).(connectedEvent)
	require.True(t, ok, "connected event expected")
	return e.conn
}

func waitResult(t *testing.T, ch <-chan error) error {
	select {
	case err := <-ch:
		return err
	case <-time.After(testTimeout):
		require.FailNow(t, "timeout waiting for the end of connection")
		return nil
	}
}

// connectNodes connects the client to the server over TCP. Returned channels deliver the results of
// Connect of the client and Accept of the server.
func connectNodes(t *testing.T, client, server *testNode) (<-chan error, <-chan error) {
	var cfg net.ListenConfig
	ln, err := cfg.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	acceptCh := make(chan error, 1)
	go func() {
		conn, acErr := ln.Accept()
		if acErr != nil {
			acceptCh <- acErr
			return
		}
		acceptCh <- server.cm.Accept(ctx, conn)
	}()
	connectCh := make(chan error, 1)
	go func() {
		connectCh <- client.cm.Connect(ctx, proto.NewTCPAddrFromString(ln.Addr().String()))
	}()
	return connectCh, acceptCh
}

func TestConnectionLifecycle(t *testing.T) {
	client := newTestNode(t, "client", 1)
	server := newTestNode(t, "server", 2)
	connectCh, acceptCh := connectNodes(t, client, server)

	// Both sides report the connection with the handshake of the other side.
	cc := client.connected(t)
	sc := server.connected(t)
	assert.Equal(t, "server", cc.Handshake().NodeName)
	assert.Equal(t, uint64(2), cc.Handshake().NodeNonce)
	assert.Equal(t, "client", sc.Handshake().NodeName)
	assert.Equal(t, uint64(1), sc.Handshake().NodeNonce)
	assert.Equal(t, "wavesT", sc.Handshake().AppName)
	assert.Equal(t, proto.NewVersion(1, 5, 0), sc.Handshake().Version)
	assert.Equal(t, proto.NewVersion(1, 5, 0), cc.Handshake().Version, "reply with the version of the client")
	assert.True(t, cc.Outgoing())
	assert.False(t, sc.Outgoing())
	assert.True(t, sc.RemoteAddrPort().Addr().Is4())

	// The message that is not handled by Fork Detector is discarded, the next one is delivered.
	cc.Send(&proto.GetBlockMessage{BlockID: proto.NewBlockIDFromSignature([64]byte{1})})
	cc.Send(&proto.ScoreMessage{Score: big.NewInt(42).Bytes()})
	me, ok := server.nextEvent(t).(messageEvent)
	require.True(t, ok, "message event expected")
	assert.Equal(t, sc, me.conn)
	score, ok := me.message.(*proto.ScoreMessage)
	require.True(t, ok, "score message expected, got %T", me.message)
	assert.Equal(t, int64(42), new(big.Int).SetBytes(score.Score).Int64())

	// Messages go in both directions.
	sc.Send(&proto.PeersMessage{})
	me, ok = client.nextEvent(t).(messageEvent)
	require.True(t, ok, "message event expected")
	assert.IsType(t, &proto.PeersMessage{}, me.message)

	// Closing of the connection by one side is reported to both sides, repeated Close is harmless.
	cc.Close()
	cc.Close()
	cde, ok := client.nextEvent(t).(disconnectedEvent)
	require.True(t, ok, "disconnected event expected")
	assert.Equal(t, cc, cde.conn)
	sde, ok := server.nextEvent(t).(disconnectedEvent)
	require.True(t, ok, "disconnected event expected")
	assert.Equal(t, sc, sde.conn)

	// The end of an established connection is not an error of Connect or Accept.
	require.NoError(t, waitResult(t, connectCh))
	require.NoError(t, waitResult(t, acceptCh))

	cc.Send(&proto.GetPeersMessage{}) // Sending to the closed connection does nothing.
}

func TestConnectionToItselfRejected(t *testing.T) {
	client := newTestNode(t, "client", 7)
	server := newTestNode(t, "server", 7) // The same nonce on both sides.
	connectCh, acceptCh := connectNodes(t, client, server)

	require.ErrorIs(t, waitResult(t, acceptCh), networking.ErrUnacceptableHandshake)
	require.Error(t, waitResult(t, connectCh))
	assert.Empty(t, client.events)
	assert.Empty(t, server.events)
}

func TestConnectFailure(t *testing.T) {
	var cfg net.ListenConfig
	ln, err := cfg.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close()) // Nobody listens on the address anymore.

	client := newTestNode(t, "client", 1)
	require.Error(t, client.cm.Connect(t.Context(), proto.NewTCPAddrFromString(addr)))
	assert.Empty(t, client.events)
}

func TestConnectionClosedByContext(t *testing.T) {
	client := newTestNode(t, "client", 1)
	server := newTestNode(t, "server", 2)

	var cfg net.ListenConfig
	ln, err := cfg.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	acceptCh := make(chan error, 1)
	go func() {
		conn, acErr := ln.Accept()
		if acErr != nil {
			acceptCh <- acErr
			return
		}
		acceptCh <- server.cm.Accept(t.Context(), conn)
	}()
	connectCh := make(chan error, 1)
	go func() {
		connectCh <- client.cm.Connect(ctx, proto.NewTCPAddrFromString(ln.Addr().String()))
	}()
	client.connected(t)
	sc := server.connected(t)

	cancel() // Shutdown of the client closes its connections.
	require.NoError(t, waitResult(t, connectCh))
	sde, ok := server.nextEvent(t).(disconnectedEvent)
	require.True(t, ok, "disconnected event expected")
	assert.Equal(t, sc, sde.conn)
	require.NoError(t, waitResult(t, acceptCh))
}

func TestProtocol(t *testing.T) {
	p, err := newProtocol(12345)
	require.NoError(t, err)

	ping, err := p.Ping()
	require.NoError(t, err)
	msg, err := proto.UnmarshalMessage(ping)
	require.NoError(t, err)
	assert.IsType(t, &proto.GetPeersMessage{}, msg)

	assert.True(t, p.IsAcceptableHandshake(nil, &proto.Handshake{NodeNonce: 1}))
	assert.False(t, p.IsAcceptableHandshake(nil, &proto.Handshake{NodeNonce: 12345}))

	for _, id := range []proto.PeerMessageID{
		proto.ContentIDGetPeers, proto.ContentIDPeers, proto.ContentIDSignatures, proto.ContentIDBlock,
		proto.ContentIDScore, proto.ContentIDInvMicroblock, proto.ContentIDPBBlock, proto.ContentIDBlockIDs,
	} {
		assert.True(t, p.IsAcceptableMessage(nil, &proto.Header{ContentID: id}), "message %d", id)
	}
	for _, id := range []proto.PeerMessageID{
		proto.ContentIDGetSignatures, proto.ContentIDGetBlock, proto.ContentIDTransaction,
		proto.ContentIDMicroblock, proto.ContentIDPBTransaction, proto.ContentIDGetBlockIDs,
		proto.ContentIDBlockSnapshot, proto.PeerMessageID(255),
	} {
		assert.False(t, p.IsAcceptableMessage(nil, &proto.Header{ContentID: id}), "message %d", id)
	}
}

func TestListenerShutdownWaitsForConnections(t *testing.T) {
	// Find a free port for the listener.
	var cfg net.ListenConfig
	ln, err := cfg.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	bind := proto.NewTCPAddrFromString(ln.Addr().String())
	require.NoError(t, ln.Close())

	client := newTestNode(t, "client", 1)
	server := newTestNode(t, "server", 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	listener := NewListener(bind, bind, server.cm, slog.New(slog.DiscardHandler))
	listener.Run(ctx)

	connectCh := make(chan error, 1)
	go func() {
		// The listener starts asynchronously, retry until it accepts the connection.
		var cErr error
		for range 50 {
			if cErr = client.cm.Connect(t.Context(), bind); cErr == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		connectCh <- cErr
	}()
	cc := client.connected(t)
	server.connected(t)

	// Shutdown of the listener returns only after the accepted connection is closed.
	cancel()
	shutdownCh := make(chan error, 1)
	go func() {
		listener.Shutdown()
		shutdownCh <- nil
	}()
	require.NoError(t, waitResult(t, shutdownCh))

	// The session of the server is already closed, so the client sees the end of the connection.
	de, ok := client.nextEvent(t).(disconnectedEvent)
	require.True(t, ok, "disconnected event expected")
	assert.Equal(t, cc, de.conn)
	require.NoError(t, waitResult(t, connectCh))
}
