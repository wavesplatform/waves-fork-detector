package main

import (
	"context"
	"log/slog"
	"math/big"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wavesplatform/gowaves/pkg/proto"
	"github.com/wavesplatform/gowaves/pkg/settings"

	"github.com/alexeykiselev/waves-fork-detector/chains"
	"github.com/alexeykiselev/waves-fork-detector/peerid"
	"github.com/alexeykiselev/waves-fork-detector/peers"
)

// testDetector is the network part of Fork Detector: the registry, the linkage and the running Distributor
// behind the connection manager.
type testDetector struct {
	*testNode
	reg     *peers.Registry
	linkage *chains.Linkage
}

func newTestDetector(t *testing.T) *testDetector {
	logger := slog.New(slog.DiscardHandler)
	reg, err := peers.NewRegistry(proto.TestNetScheme, proto.TCPAddr{},
		[]proto.Version{proto.NewVersion(1, 5, 0)}, t.TempDir(), logger)
	require.NoError(t, err)
	linkage, err := chains.NewLinkage(t.TempDir(), proto.TestNetScheme, settings.MustTestNetSettings().Genesis, logger)
	require.NoError(t, err)

	events := make(chan networkEvent, eventsQueueSize)
	cm, err := NewConnectionManager(proto.TestNetScheme, "detector", 1000, proto.TCPAddr{}, reg, events,
		logger, slog.DiscardHandler, logger)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	d := NewDistributor(proto.TestNetScheme, linkage, reg, events, logger)
	d.Run(ctx)
	t.Cleanup(func() {
		cancel()
		d.Shutdown()
		linkage.Close()
		require.NoError(t, reg.Close())
	})
	return &testDetector{testNode: &testNode{cm: cm, events: events}, reg: reg, linkage: linkage}
}

func (d *testDetector) requireConnected(t *testing.T, expected ...peerid.ID) {
	want := make(map[peerid.ID]struct{}, len(expected))
	for _, id := range expected {
		want[id] = struct{}{}
	}
	require.Eventually(t, func() bool { return assert.ObjectsAreEqual(want, d.reg.ConnectedPeers()) },
		testTimeout, 10*time.Millisecond, "connected peers: %v", d.reg.ConnectedPeers())
}

func (d *testDetector) requireScore(t *testing.T, id peerid.ID, score int64) {
	require.Eventually(t, func() bool {
		p, err := d.reg.Peer(id)
		return err == nil && p.Score != nil && p.Score.Int64() == score
	}, testTimeout, 10*time.Millisecond, "score of %s", id)
}

func TestNodesOnSameAddressAreSeparatePeers(t *testing.T) {
	detector := newTestDetector(t)
	// All nodes connect from the same loopback address, they differ by nonce only.
	first := newTestNode(t, "first", 1)
	second := newTestNode(t, "second", 2)
	loopback := netip.MustParseAddr("127.0.0.1")
	id1 := peerid.New(loopback, 1)
	id2 := peerid.New(loopback, 2)

	connectNodes(t, first, detector.testNode)
	connectNodes(t, second, detector.testNode)
	c1 := first.connected(t)
	c2 := second.connected(t)
	detector.requireConnected(t, id1, id2)

	// Messages are attributed to the peer that sent them.
	c1.Send(&proto.ScoreMessage{Score: big.NewInt(100).Bytes()})
	c2.Send(&proto.ScoreMessage{Score: big.NewInt(200).Bytes()})
	detector.requireScore(t, id1, 100)
	detector.requireScore(t, id2, 200)
	onAddr, err := detector.reg.PeersOnAddr(loopback)
	require.NoError(t, err)
	assert.Len(t, onAddr, 2)

	// The second connection of the same node is refused and closed, the first one stays.
	duplicate := newTestNode(t, "duplicate", 1)
	connectCh, _ := connectNodes(t, duplicate, detector.testNode)
	dc := duplicate.connected(t)
	de, ok := duplicate.nextEvent(t).(disconnectedEvent)
	require.True(t, ok, "disconnected event expected")
	assert.Equal(t, dc, de.conn)
	require.NoError(t, waitResult(t, connectCh))
	detector.requireConnected(t, id1, id2)
	c1.Send(&proto.ScoreMessage{Score: big.NewInt(101).Bytes()})
	detector.requireScore(t, id1, 101)

	// The end of one connection does not unregister the other node on the same address.
	c1.Close()
	detector.requireConnected(t, id2)
	c2.Send(&proto.ScoreMessage{Score: big.NewInt(201).Bytes()})
	detector.requireScore(t, id2, 201)
}

func TestRestartedNodeInheritsLeash(t *testing.T) {
	detector := newTestDetector(t)
	loopback := netip.MustParseAddr("127.0.0.1")
	genesis := settings.MustTestNetSettings().Genesis.BlockID()

	// The leash of a node of a previous run of Fork Detector, converted from the old format with zero nonce.
	old := peerid.New(loopback, 0)
	require.NoError(t, detector.linkage.MoveLeash(genesis, old))

	// The node connects with a new nonce and takes the leash over.
	node := newTestNode(t, "node", 42)
	connectNodes(t, node, detector.testNode)
	node.connected(t)
	id := peerid.New(loopback, 42)
	detector.requireConnected(t, id)
	require.Eventually(t, func() bool {
		has, err := detector.linkage.HasLeash(id)
		return err == nil && has
	}, testTimeout, 10*time.Millisecond)
	has, err := detector.linkage.HasLeash(old)
	require.NoError(t, err)
	assert.False(t, has)
}
