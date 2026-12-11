package peers

import (
	"math/big"
	"net/netip"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

func testPeer(ap string, nonce uint64) Peer {
	return Peer{
		AddressPort: netip.MustParseAddrPort(ap),
		Nonce:       nonce,
		Name:        "name",
		Version:     proto.NewVersion(1, 2, 3),
		State:       PeerConnected,
		Score:       big.NewInt(123),
		LastSeen:    time.Now().Add(-time.Hour).Round(time.Second),
	}
}

func TestPutGetPeer(t *testing.T) {
	st, err := newStorage(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, st.close()) }()

	p := testPeer("8.8.8.8:12345", 1234567890)
	require.NoError(t, st.putPeer(p))
	p2, err := st.peer(p.ID())
	require.NoError(t, err)
	assert.Equal(t, p, p2)

	// The update of one peer does not touch the other peer on the same address.
	neighbour := testPeer("8.8.8.8:12346", 1)
	require.NoError(t, st.putPeer(neighbour))
	p.Score = big.NewInt(345)
	require.NoError(t, st.putPeer(p))
	p3, err := st.peer(p.ID())
	require.NoError(t, err)
	assert.Equal(t, p, p3)
	n2, err := st.peer(neighbour.ID())
	require.NoError(t, err)
	assert.Equal(t, neighbour, n2)
}

func TestPeerKeyIsBinary(t *testing.T) {
	id := peerid.New(netip.MustParseAddr("8.8.4.4"), 0x0102030405060708)
	key := peerKey(id)
	assert.Equal(t, []byte{peerPrefix, 8, 8, 4, 4, 1, 2, 3, 4, 5, 6, 7, 8}, key)
	restored, err := peerFromKey(key)
	require.NoError(t, err)
	assert.Equal(t, id, restored)

	ap := netip.MustParseAddrPort("8.8.4.4:6868")
	key = addressKey(ap)
	assert.Equal(t, []byte{addressPrefix, 8, 8, 4, 4, 0x1a, 0xd4}, key)
	restoredAddress, err := addressFromKey(key)
	require.NoError(t, err)
	assert.Equal(t, ap, restoredAddress)
}

func TestPeersOnAddr(t *testing.T) {
	st, err := newStorage(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, st.close()) }()

	for _, p := range []Peer{
		testPeer("8.8.8.8:1", 2), testPeer("8.8.8.8:2", 1), testPeer("8.8.8.7:1", 1), testPeer("8.8.8.9:1", 1),
		testPeer("8.8.8.8:3", 18446744073709551615),
	} {
		require.NoError(t, st.putPeer(p))
	}
	require.NoError(t, st.putAddress(Address{AddressPort: netip.MustParseAddrPort("8.8.8.8:1")}))

	on, err := st.peersOnAddr(netip.MustParseAddr("8.8.8.8"))
	require.NoError(t, err)
	// Peers are ordered by nonce inside the address.
	assert.Equal(t, []string{"8.8.8.8-1", "8.8.8.8-2", "8.8.8.8-18446744073709551615"}, peerIDs(on))

	all, err := st.peers()
	require.NoError(t, err)
	assert.Len(t, all, 5)

	require.NoError(t, st.deletePeers([]peerid.ID{on[0].ID(), on[2].ID()}))
	on, err = st.peersOnAddr(netip.MustParseAddr("8.8.8.8"))
	require.NoError(t, err)
	assert.Equal(t, []string{"8.8.8.8-2"}, peerIDs(on))
}

func TestPutGetAddress(t *testing.T) {
	st, err := newStorage(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, st.close()) }()

	a := Address{
		AddressPort: netip.MustParseAddrPort("8.8.8.8:6868"),
		Version:     proto.NewVersion(1, 5, 0),
		State:       PeerUnknown,
		NextAttempt: time.Now().Add(time.Hour).Round(time.Second),
		LastSeen:    time.Now().Add(-time.Hour).Round(time.Second),
	}
	other := a
	other.AddressPort = netip.MustParseAddrPort("8.8.8.8:6869") // Other port on the same IP.
	other.State = PeerHostile
	require.NoError(t, st.putAddress(a))
	require.NoError(t, st.putAddress(other))

	a2, err := st.address(a.AddressPort)
	require.NoError(t, err)
	assert.Equal(t, a, a2)
	ok, err := st.hasAddress(other.AddressPort)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = st.hasAddress(netip.MustParseAddrPort("8.8.8.8:1"))
	require.NoError(t, err)
	assert.False(t, ok)

	all, err := st.addresses()
	require.NoError(t, err)
	assert.Equal(t, []Address{a, other}, all)

	require.NoError(t, st.deleteAddresses([]netip.AddrPort{a.AddressPort}))
	all, err = st.addresses()
	require.NoError(t, err)
	assert.Equal(t, []Address{other}, all)
}

func TestLegacyRecordsMigration(t *testing.T) {
	path := t.TempDir()
	st, err := newStorage(path)
	require.NoError(t, err)
	now := time.Now().Round(time.Second)
	next := now.Add(time.Hour)
	// Records of previous versions: the key is 4 bytes of IPv4 address.
	for _, rec := range []struct {
		key   []byte
		value map[uint64]any
	}{
		// Connected node with known port.
		{[]byte{1, 1, 1, 1}, map[uint64]any{
			0: 6868, 1: uint64(325196), 2: "node", 3: "1.5.0", 4: PeerConnected, 5: next, 6: big.NewInt(77), 7: now}},
		// Address that was never connected.
		{[]byte{2, 2, 2, 2}, map[uint64]any{0: 6868, 3: "1.4.0", 4: PeerUnknown, 5: next, 7: now}},
		// Hostile address.
		{[]byte{3, 3, 3, 3}, map[uint64]any{0: 6868, 2: "bad(wavesW)", 3: "1.5.0", 4: PeerHostile, 7: now}},
		// Connected node that declared no address, the record of a previous version without last seen time.
		{[]byte{4, 4, 4, 4}, map[uint64]any{0: 0, 1: uint64(5), 2: "nat", 3: "1.5.0", 4: PeerConnected}},
		// Incoming connection that never completed a handshake.
		{[]byte{5, 5, 5, 5}, map[uint64]any{0: 0, 3: "1.5.0", 4: PeerUnknown, 7: now}},
	} {
		data, mErr := cbor.Marshal(rec.value)
		require.NoError(t, mErr)
		require.NoError(t, st.db.Put(rec.key, data, nil))
	}
	current := testPeer("9.9.9.9:6868", 9)
	require.NoError(t, st.putPeer(current))
	require.NoError(t, st.close())

	st, err = newStorage(path) // Records are converted on opening.
	require.NoError(t, err)
	defer func() { require.NoError(t, st.close()) }()

	peers, err := st.peers()
	require.NoError(t, err)
	assert.Equal(t, []string{"1.1.1.1-325196", "4.4.4.4-5", "9.9.9.9-9"}, peerIDs(peers))
	assert.Equal(t, Peer{
		AddressPort: netip.MustParseAddrPort("1.1.1.1:6868"), Nonce: 325196, Name: "node",
		Version: proto.NewVersion(1, 5, 0), State: PeerConnected, Score: big.NewInt(77), LastSeen: now,
	}, peers[0])
	assert.Equal(t, "nat", peers[1].Name)
	assert.True(t, peers[1].LastSeen.IsZero())

	addresses, err := st.addresses()
	require.NoError(t, err)
	assert.Equal(t, []Address{
		{AddressPort: netip.MustParseAddrPort("1.1.1.1:6868"), Version: proto.NewVersion(1, 5, 0),
			State: PeerConnected, NextAttempt: next, LastSeen: now},
		{AddressPort: netip.MustParseAddrPort("2.2.2.2:6868"), Version: proto.NewVersion(1, 4, 0),
			State: PeerUnknown, NextAttempt: next, LastSeen: now},
		{AddressPort: netip.MustParseAddrPort("3.3.3.3:6868"), Version: proto.NewVersion(1, 5, 0),
			State: PeerHostile, LastSeen: now},
	}, addresses)

	// No old records left, the second opening changes nothing.
	it := st.db.NewIterator(nil, nil)
	for it.Next() {
		assert.NotEqual(t, legacyKeySize, len(it.Key()))
	}
	it.Release()
}
