package peers

import (
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

func TestNextVersion5(t *testing.T) {
	vs := newVersions([]proto.Version{
		proto.NewVersion(0, 1, 0),
		proto.NewVersion(0, 2, 0),
		proto.NewVersion(0, 3, 0),
		proto.NewVersion(0, 4, 0),
		proto.NewVersion(0, 5, 0),
	})
	v := vs.bestVersion()
	assert.Equal(t, proto.NewVersion(0, 5, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(0, 4, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(0, 3, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(0, 2, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(0, 1, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(0, 5, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(0, 4, 0), v)
}

func TestNextVersion2(t *testing.T) {
	vs := newVersions([]proto.Version{
		proto.NewVersion(1, 5, 4),
		proto.NewVersion(1, 4, 18),
	})
	v := vs.bestVersion()
	assert.Equal(t, proto.NewVersion(1, 5, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(1, 4, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(1, 5, 0), v)
	v = vs.nextVersion(v)
	assert.Equal(t, proto.NewVersion(1, 4, 0), v)
}

func TestNextVersionZero(t *testing.T) {
	vs := newVersions([]proto.Version{
		proto.NewVersion(1, 5, 4),
		proto.NewVersion(1, 4, 18),
	})
	v := vs.nextVersion(proto.Version{})
	assert.Equal(t, proto.NewVersion(1, 5, 0), v)
}

func newTestRegistry(t *testing.T) *Registry {
	r, err := NewRegistry(proto.TestNetScheme, proto.TCPAddr{},
		[]proto.Version{proto.NewVersion(1, 5, 0), proto.NewVersion(1, 4, 0)},
		t.TempDir(), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func putTestPeer(t *testing.T, r *Registry, ap string, nonce uint64, state State, lastSeen time.Time) peerid.ID {
	p := Peer{
		AddressPort: netip.MustParseAddrPort(ap),
		Nonce:       nonce,
		Version:     proto.NewVersion(1, 5, 0),
		State:       state,
		LastSeen:    lastSeen,
	}
	require.NoError(t, r.storage.putPeer(p))
	return p.ID()
}

func putTestAddress(t *testing.T, r *Registry, ap string, state State, lastSeen time.Time) netip.AddrPort {
	a := Address{
		AddressPort: netip.MustParseAddrPort(ap),
		Version:     proto.NewVersion(1, 5, 0),
		State:       state,
		LastSeen:    lastSeen,
	}
	require.NoError(t, r.storage.putAddress(a))
	return a.AddressPort
}

func peerIDs(peers []Peer) []string {
	r := make([]string, len(peers))
	for i, p := range peers {
		r[i] = p.ID().String()
	}
	return r
}

func addressStrings(addresses []Address) []string {
	r := make([]string, len(addresses))
	for i, a := range addresses {
		r[i] = a.AddressPort.String()
	}
	return r
}

type testConnection struct {
	handshake proto.Handshake
	remote    netip.AddrPort
	outgoing  bool
	sent      []proto.Message
	closed    int
}

// newTestConnection creates an incoming connection from the remote address of the node of TestNet with
// the given nonce. The node declares the given port on its address, zero means no declared address.
func newTestConnection(remote string, nonce uint64, declaredPort uint16) *testConnection {
	ap := netip.MustParseAddrPort(remote)
	hs := proto.Handshake{AppName: "wavesT", Version: proto.NewVersion(1, 5, 0), NodeName: "node", NodeNonce: nonce}
	if declaredPort != 0 {
		hs.DeclaredAddr = proto.HandshakeTCPAddr(
			proto.NewTCPAddrFromString(netip.AddrPortFrom(ap.Addr(), declaredPort).String()))
	}
	return &testConnection{handshake: hs, remote: ap}
}

// newOutgoingTestConnection creates a connection established by the registry to the given address.
func newOutgoingTestConnection(t *testing.T, r *Registry, address string, nonce uint64) *testConnection {
	ap := netip.MustParseAddrPort(address)
	c := newTestConnection(address, nonce, ap.Port())
	c.outgoing = true
	_, err := r.SuggestVersion(ap)
	require.NoError(t, err)
	return c
}

func (c *testConnection) Send(msg proto.Message)         { c.sent = append(c.sent, msg) }
func (c *testConnection) Handshake() proto.Handshake     { return c.handshake }
func (c *testConnection) RemoteAddrPort() netip.AddrPort { return c.remote }
func (c *testConnection) Outgoing() bool                 { return c.outgoing }
func (c *testConnection) Close()                         { c.closed++ }

func TestRegisterPeer(t *testing.T) {
	r := newTestRegistry(t)
	c := newTestConnection("10.0.0.1:50000", 7, 6868)

	id, err := r.RegisterPeer(c)
	require.NoError(t, err)
	assert.Equal(t, "10.0.0.1-7", id.String())
	registered, ok := r.Registered(c)
	assert.True(t, ok)
	assert.Equal(t, id, registered)
	assert.Equal(t, map[peerid.ID]struct{}{id: {}}, r.ConnectedPeers())

	connections, err := r.Connections()
	require.NoError(t, err)
	require.Len(t, connections, 1)
	assert.Equal(t, id, connections[0].ID())
	assert.Equal(t, PeerConnected, connections[0].State)
	assert.Equal(t, "node", connections[0].Name)
	assert.Equal(t, "10.0.0.1:6868", connections[0].AddressPort.String())

	// Requests to the peer are sent over the registered connection.
	connections[0].RequestBlock(proto.NewBlockIDFromSignature([64]byte{1}))
	require.Len(t, c.sent, 1)
	assert.IsType(t, &proto.GetBlockMessage{}, c.sent[0])
	connections[0].RequestBlockIDs([]proto.BlockID{proto.NewBlockIDFromSignature([64]byte{1})})
	require.Len(t, c.sent, 2)
	assert.IsType(t, &proto.GetBlockIDsMessage{}, c.sent[1])

	// The declared address of the peer becomes a known address, but it is not available while connected.
	known, err := r.KnownAddresses()
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.1:6868"}, addressStrings(known))
	available, err := r.TakeAvailableAddresses()
	require.NoError(t, err)
	assert.Empty(t, available)
}

func TestPeersOnSameAddress(t *testing.T) {
	r := newTestRegistry(t)
	first := newTestConnection("10.0.0.1:50000", 1, 6868)
	second := newTestConnection("10.0.0.1:50001", 2, 6869)
	other := newTestConnection("10.0.0.2:50000", 1, 6868)

	id1, err := r.RegisterPeer(first)
	require.NoError(t, err)
	id2, err := r.RegisterPeer(second)
	require.NoError(t, err)
	id3, err := r.RegisterPeer(other)
	require.NoError(t, err)
	assert.NotEqual(t, id1, id2)

	// All three are connected, the nodes on the same address do not replace each other.
	connections, err := r.Connections()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"10.0.0.1-1", "10.0.0.1-2", "10.0.0.2-1"}, peerIDs(connections))

	// Every peer has its own score.
	require.NoError(t, r.UpdatePeerScore(id1, big.NewInt(100)))
	require.NoError(t, r.UpdatePeerScore(id2, big.NewInt(200)))
	p1, err := r.Peer(id1)
	require.NoError(t, err)
	p2, err := r.Peer(id2)
	require.NoError(t, err)
	assert.Equal(t, int64(100), p1.Score.Int64())
	assert.Equal(t, int64(200), p2.Score.Int64())

	// The address selects all peers on it.
	onAddr, err := r.PeersOnAddr(netip.MustParseAddr("10.0.0.1"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"10.0.0.1-1", "10.0.0.1-2"}, peerIDs(onAddr))
	onAddr, err = r.PeersOnAddr(netip.MustParseAddr("10.0.0.3"))
	require.NoError(t, err)
	assert.Empty(t, onAddr)

	// The end of one connection does not affect the other peer on the same address.
	require.NoError(t, r.UnregisterConnection(first))
	_, ok := r.Registered(first)
	assert.False(t, ok)
	_, ok = r.Registered(second)
	assert.True(t, ok)
	assert.Equal(t, map[peerid.ID]struct{}{id2: {}, id3: {}}, r.ConnectedPeers())
	require.NoError(t, r.UnregisterConnection(first), "repeated unregistration is harmless")
}

func TestSecondConnectionOfSamePeerRefused(t *testing.T) {
	r := newTestRegistry(t)
	first := newTestConnection("10.0.0.1:50000", 1, 6868)
	duplicate := newTestConnection("10.0.0.1:50001", 1, 6868) // The same node connected again.

	id, err := r.RegisterPeer(first)
	require.NoError(t, err)
	_, err = r.RegisterPeer(duplicate)
	require.ErrorIs(t, err, ErrAlreadyConnected)

	// The refused connection does not unregister the peer when it is closed.
	_, ok := r.Registered(duplicate)
	assert.False(t, ok)
	require.NoError(t, r.UnregisterConnection(duplicate))
	registered, ok := r.Registered(first)
	assert.True(t, ok)
	assert.Equal(t, id, registered)

	// After the end of the first connection the peer can connect again.
	require.NoError(t, r.UnregisterConnection(first))
	_, err = r.RegisterPeer(duplicate)
	require.NoError(t, err)
}

func TestHostilePeers(t *testing.T) {
	for _, test := range []struct {
		name    string
		app     string
		version proto.Version
	}{
		{"other network", "wavesW", proto.NewVersion(1, 5, 0)},
		{"empty application name", "", proto.NewVersion(1, 5, 0)},
		{"version is too new", "wavesT", proto.NewVersion(1, 7, 0)},
		{"other major version", "wavesT", proto.NewVersion(2, 5, 0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newTestRegistry(t)
			c := newTestConnection("10.0.0.1:50000", 1, 0)
			c.handshake.AppName = test.app
			c.handshake.Version = test.version
			neighbour := newTestConnection("10.0.0.1:50001", 2, 0)

			id, err := r.RegisterPeer(c)
			require.ErrorIs(t, err, ErrHostile)
			_, ok := r.Registered(c)
			assert.False(t, ok)
			p, err := r.Peer(id)
			require.NoError(t, err)
			assert.Equal(t, PeerHostile, p.State)

			// The hostile peer stays hostile even with a good handshake.
			again := newTestConnection("10.0.0.1:50002", 1, 0)
			_, err = r.RegisterPeer(again)
			require.ErrorIs(t, err, ErrHostile)

			// Another node on the same address is not affected.
			_, err = r.RegisterPeer(neighbour)
			require.NoError(t, err)
		})
	}
}

func TestHostilePeerOnOutgoingConnection(t *testing.T) {
	r := newTestRegistry(t)
	c := newOutgoingTestConnection(t, r, "10.0.0.1:6868", 1)
	c.handshake.AppName = "wavesW"
	neighbour := newOutgoingTestConnection(t, r, "10.0.0.1:6869", 2)

	_, err := r.RegisterPeer(c)
	require.ErrorIs(t, err, ErrHostile)

	// The address of the hostile node is not used anymore, but the other address on the same IP is.
	_, err = r.SuggestVersion(c.remote)
	require.Error(t, err)
	_, err = r.SuggestVersion(neighbour.remote)
	require.NoError(t, err)
	_, err = r.RegisterPeer(neighbour)
	require.NoError(t, err)
}

func TestAcceptableVersions(t *testing.T) {
	r := newTestRegistry(t) // Versions 1.5 and 1.4 are acceptable.
	for i, v := range []proto.Version{proto.NewVersion(1, 5, 3), proto.NewVersion(1, 4, 0), proto.NewVersion(1, 6, 1)} {
		c := newTestConnection("10.0.0.1:50000", uint64(i+1), 0)
		c.handshake.Version = v
		_, err := r.RegisterPeer(c)
		require.NoError(t, err, "version %s", v)
	}
	assert.Equal(t, proto.NewVersion(1, 4, 0), r.ReplyVersion(proto.NewVersion(1, 4, 22)))
	assert.Equal(t, proto.NewVersion(1, 5, 0), r.ReplyVersion(proto.NewVersion(1, 5, 1)))
	assert.Equal(t, proto.NewVersion(1, 5, 0), r.ReplyVersion(proto.NewVersion(1, 9, 0)))
}

func TestSuggestVersionCyclesVersions(t *testing.T) {
	r := newTestRegistry(t)
	ap := netip.MustParseAddrPort("10.0.0.1:6868")
	var suggested []proto.Version
	for range 3 {
		v, err := r.SuggestVersion(ap)
		require.NoError(t, err)
		suggested = append(suggested, v)
	}
	assert.Equal(t, []proto.Version{
		proto.NewVersion(1, 5, 0), proto.NewVersion(1, 4, 0), proto.NewVersion(1, 5, 0),
	}, suggested)

	// After the successful connection the version of the node is used.
	c := newTestConnection(ap.String(), 1, ap.Port())
	c.outgoing = true
	c.handshake.Version = proto.NewVersion(1, 4, 7)
	_, err := r.RegisterPeer(c)
	require.NoError(t, err)
	v, err := r.SuggestVersion(ap)
	require.NoError(t, err)
	assert.Equal(t, proto.NewVersion(1, 4, 7), v)
}

func TestRestartedNodeReplacesItsPreviousRecord(t *testing.T) {
	r := newTestRegistry(t)
	before := newOutgoingTestConnection(t, r, "10.0.0.1:6868", 1)
	neighbour := newOutgoingTestConnection(t, r, "10.0.0.1:6869", 5)
	_, err := r.RegisterPeer(before)
	require.NoError(t, err)
	_, err = r.RegisterPeer(neighbour)
	require.NoError(t, err)
	require.NoError(t, r.UnregisterConnection(before))
	require.NoError(t, r.UnregisterConnection(neighbour))

	// The node on the same address and port returns with a new nonce.
	after := newTestConnection("10.0.0.1:6868", 2, 6868)
	after.outgoing = true
	_, err = r.RegisterPeer(after)
	require.NoError(t, err)

	// Its previous record is gone, the record of the node on the other port stays.
	all, err := r.Peers()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"10.0.0.1-2", "10.0.0.1-5"}, peerIDs(all))
}

func TestAvailableAddresses(t *testing.T) {
	r := newTestRegistry(t)
	a1 := netip.MustParseAddrPort("10.0.0.1:6868")
	a2 := netip.MustParseAddrPort("10.0.0.1:6869") // Another node on the same IP.
	a3 := netip.MustParseAddrPort("10.0.0.2:6868")
	added := r.AppendAddresses([]*net.TCPAddr{
		net.TCPAddrFromAddrPort(a1), net.TCPAddrFromAddrPort(a2), net.TCPAddrFromAddrPort(a3),
		net.TCPAddrFromAddrPort(a1),                                     // Duplicate.
		net.TCPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:1")), // Loopback.
		net.TCPAddrFromAddrPort(netip.MustParseAddrPort("10.0.0.3:0")),  // No port.
		net.TCPAddrFromAddrPort(netip.MustParseAddrPort("[::1]:6868")),  // Not IPv4.
	})
	assert.Equal(t, 3, added)

	available, err := r.TakeAvailableAddresses()
	require.NoError(t, err)
	assert.ElementsMatch(t, []netip.AddrPort{a1, a2, a3}, available)
	// Taken addresses are pending.
	available, err = r.TakeAvailableAddresses()
	require.NoError(t, err)
	assert.Empty(t, available)

	// The failed attempt delays the address.
	require.NoError(t, r.FailAttempt(a3))
	// The successful connection occupies the address until it is closed.
	c := newOutgoingTestConnection(t, r, a1.String(), 1)
	_, err = r.RegisterPeer(c)
	require.NoError(t, err)
	available, err = r.TakeAvailableAddresses()
	require.NoError(t, err)
	assert.Empty(t, available)

	known, err := r.KnownAddresses()
	require.NoError(t, err)
	states := make(map[string]State, len(known))
	for _, a := range known {
		states[a.AddressPort.String()] = a.State
		if a.AddressPort == a3 {
			assert.True(t, a.NextAttempt.After(time.Now()))
		}
	}
	assert.Equal(t, map[string]State{
		a1.String(): PeerConnected, a2.String(): PeerUnknown, a3.String(): PeerUnknown,
	}, states)

	// After the disconnection the next attempt is delayed.
	require.NoError(t, r.UnregisterConnection(c))
	a, err := r.storage.address(a1)
	require.NoError(t, err)
	assert.True(t, a.NextAttempt.After(time.Now()))
}

func TestActivePeers(t *testing.T) {
	r := newTestRegistry(t)
	now := time.Now().Round(time.Second)
	putTestPeer(t, r, "1.1.1.1:6868", 1, PeerConnected, now.Add(-time.Hour))            // Recently seen.
	putTestPeer(t, r, "1.1.1.1:6868", 2, PeerConnected, now.Add(-2*time.Hour))          // The same address again.
	putTestPeer(t, r, "1.1.1.1:6869", 3, PeerConnected, now.Add(-time.Hour))            // Other port on the same IP.
	putTestPeer(t, r, "2.2.2.2:6868", 1, PeerConnected, now.Add(-100*time.Hour))        // Seen too long ago.
	putTestPeer(t, r, "3.3.3.3:0", 1, PeerConnected, now.Add(-time.Hour))               // Unknown port.
	putTestPeer(t, r, "5.5.5.5:6868", 1, PeerHostile, now.Add(-time.Hour))              // Hostile.
	putTestPeer(t, r, "6.6.6.6:6868", 1, PeerConnected, time.Time{})                    // No last seen time.
	id := putTestPeer(t, r, "7.7.7.7:6868", 1, PeerConnected, now.Add(-1000*time.Hour)) // Connected right now.
	r.connections[id] = registration{}

	active, err := r.ActivePeers()
	require.NoError(t, err)
	addresses := make([]string, len(active))
	for i, p := range active {
		addresses[i] = p.AddressPort.String()
	}
	assert.ElementsMatch(t, []string{"1.1.1.1:6868", "1.1.1.1:6869", "7.7.7.7:6868"}, addresses)
}

func TestPruneStalePeers(t *testing.T) {
	r := newTestRegistry(t)
	now := time.Now().Round(time.Second)
	old := now.Add(-31 * 24 * time.Hour)
	putTestPeer(t, r, "1.1.1.1:6868", 1, PeerConnected, now.Add(-time.Hour)) // Fresh.
	putTestPeer(t, r, "1.1.1.1:6868", 2, PeerConnected, old)                 // Stale on the same address.
	putTestPeer(t, r, "4.4.4.4:6868", 1, PeerHostile, old)                   // Stale hostile.
	putTestPeer(t, r, "5.5.5.5:6868", 1, PeerConnected, time.Time{})         // No last seen time, gets backfilled.
	connected := putTestPeer(t, r, "6.6.6.6:6868", 1, PeerConnected, old)    // Connected right now.
	r.connections[connected] = registration{declared: netip.MustParseAddrPort("6.6.6.6:6868")}

	putTestAddress(t, r, "1.1.1.1:6868", PeerConnected, now.Add(-time.Hour)) // Fresh.
	putTestAddress(t, r, "2.2.2.2:6868", PeerConnected, old)                 // Stale.
	putTestAddress(t, r, "3.3.3.3:6868", PeerUnknown, old)                   // Stale, never connected.
	putTestAddress(t, r, "5.5.5.5:6868", PeerUnknown, time.Time{})           // No last seen time.
	putTestAddress(t, r, "6.6.6.6:6868", PeerConnected, old)                 // Address of connected peer.
	pending := putTestAddress(t, r, "7.7.7.7:6868", PeerUnknown, old)        // Pending connection.
	seed := putTestAddress(t, r, "8.8.8.8:6868", PeerUnknown, old)           // Seed.
	r.pending[pending] = struct{}{}
	require.Zero(t, r.AppendSeedAddresses([]*net.TCPAddr{net.TCPAddrFromAddrPort(seed)}))

	n, err := r.PruneStalePeers()
	require.NoError(t, err)
	assert.Equal(t, 4, n) // Two peers and two addresses.

	all, err := r.storage.peers()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"1.1.1.1-1", "5.5.5.5-1", "6.6.6.6-1"}, peerIDs(all))
	known, err := r.KnownAddresses()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"1.1.1.1:6868", "5.5.5.5:6868", "6.6.6.6:6868", "7.7.7.7:6868", "8.8.8.8:6868",
	}, addressStrings(known))

	// Records without the last seen time start counting from now.
	backfilled, err := r.storage.peer(peerid.New(netip.MustParseAddr("5.5.5.5"), 1))
	require.NoError(t, err)
	assert.False(t, backfilled.LastSeen.IsZero())
	address, err := r.storage.address(netip.MustParseAddrPort("5.5.5.5:6868"))
	require.NoError(t, err)
	assert.False(t, address.LastSeen.IsZero())

	// Nothing more to remove, and the retained records keep their timestamps.
	n, err = r.PruneStalePeers()
	require.NoError(t, err)
	assert.Zero(t, n)
	retained, err := r.storage.address(seed)
	require.NoError(t, err)
	assert.Equal(t, old, retained.LastSeen)
}
