package chains

import (
	"fmt"
	"log/slog"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/wavesplatform/gowaves/pkg/crypto"
	"github.com/wavesplatform/gowaves/pkg/proto"
	"github.com/wavesplatform/gowaves/pkg/settings"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

func TestPutBlock(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)
	bl2 := createNthBlock(t, id1, 2)

	a := peerid.New(netip.MustParseAddr("8.8.8.8"), 1)

	err := lk.PutBlock(bl2, a)
	require.NoError(t, err)

	ok, err := lk.hasBlock(bl2.BlockID())
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestLeashUpdate(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)
	bl2 := createNthBlock(t, id1, 2)
	bl3 := createNthBlock(t, bl2.BlockID(), 3)

	a := peerid.New(netip.MustParseAddr("8.8.8.8"), 1)
	id, err := lk.Leash(a)
	assert.NoError(t, err)
	assert.Equal(t, id1, id)

	err = lk.PutBlock(bl2, a)
	require.NoError(t, err)

	ok, err := lk.hasBlock(bl2.BlockID())
	require.NoError(t, err)
	assert.True(t, ok)
	id, err = lk.Leash(a)
	require.NoError(t, err)
	assert.Equal(t, bl2.BlockID(), id)

	err = lk.PutBlock(bl3, a)
	require.NoError(t, err)

	ok, err = lk.hasBlock(bl3.BlockID())
	require.NoError(t, err)
	assert.True(t, ok)
	id, err = lk.Leash(a)
	require.NoError(t, err)
	assert.Equal(t, bl3.BlockID(), id)
}

func TestMultipleLeashes(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)

	bl2 := createNthBlock(t, id1, 2)
	bl3 := createNthBlock(t, bl2.BlockID(), 3)

	a := peerid.New(netip.MustParseAddr("8.8.8.8"), 1)
	b := peerid.New(netip.MustParseAddr("9.9.9.9"), 2)

	id, err := lk.Leash(a)
	assert.NoError(t, err)
	assert.Equal(t, id1, id)
	id, err = lk.Leash(b)
	assert.NoError(t, err)
	assert.Equal(t, id1, id)

	err = lk.PutBlock(bl2, a)
	require.NoError(t, err)

	id, err = lk.Leash(a)
	require.NoError(t, err)
	assert.Equal(t, bl2.BlockID(), id)

	err = lk.PutBlock(bl3, a)
	require.NoError(t, err)

	id, err = lk.Leash(a)
	require.NoError(t, err)
	assert.Equal(t, bl3.BlockID(), id)

	err = lk.PutBlock(bl2, b)
	require.NoError(t, err)

	id, err = lk.Leash(b)
	require.NoError(t, err)
	assert.Equal(t, bl2.BlockID(), id)

	err = lk.PutBlock(bl3, b)
	require.NoError(t, err)

	id, err = lk.Leash(b)
	require.NoError(t, err)
	assert.Equal(t, bl3.BlockID(), id)
}

func TestHeads(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)

	bl2 := createNthBlock(t, id1, 2)
	bl31 := createNthBlock(t, bl2.BlockID(), 31)
	bl32 := createNthBlock(t, bl2.BlockID(), 32)
	bl41 := createNthBlock(t, bl31.BlockID(), 41)
	bl42 := createNthBlock(t, bl32.BlockID(), 42)
	bl43 := createNthBlock(t, bl32.BlockID(), 43)

	a := peerid.New(netip.MustParseAddr("8.8.8.8"), 1)
	b := peerid.New(netip.MustParseAddr("9.9.9.9"), 2)

	h1 := Head{ID: 1, BlockID: bl2.BlockID()}
	err := lk.PutBlock(bl2, a)
	require.NoError(t, err)
	heads, err := lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 1, len(heads))
	assert.ElementsMatch(t, []Head{h1}, heads)

	h1.BlockID = bl31.BlockID()
	err = lk.PutBlock(bl31, a)
	require.NoError(t, err)
	heads, err = lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 1, len(heads))
	assert.ElementsMatch(t, []Head{h1}, heads)

	h2 := Head{ID: 2, BlockID: bl32.BlockID()}
	err = lk.PutBlock(bl32, b)
	require.NoError(t, err)
	heads, err = lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 2, len(heads))
	assert.ElementsMatch(t, []Head{h1, h2}, heads)

	h1.BlockID = bl41.BlockID()
	err = lk.PutBlock(bl41, a)
	require.NoError(t, err)
	heads, err = lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 2, len(heads))
	assert.ElementsMatch(t, []Head{h1, h2}, heads)

	h2.BlockID = bl42.BlockID()
	err = lk.PutBlock(bl42, b)
	require.NoError(t, err)
	heads, err = lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 2, len(heads))
	assert.ElementsMatch(t, []Head{h1, h2}, heads)

	h3 := Head{ID: 3, BlockID: bl43.BlockID()}
	err = lk.PutBlock(bl43, b)
	require.NoError(t, err)
	heads, err = lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 3, len(heads))
	assert.ElementsMatch(t, []Head{h1, h2, h3}, heads)
}

func TestForkSimple(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)

	bl2 := createNthBlock(t, id1, 2)
	bl31 := createNthBlock(t, bl2.BlockID(), 31)
	bl32 := createNthBlock(t, bl2.BlockID(), 32)

	a := peerid.New(netip.MustParseAddr("8.8.8.8"), 1)
	b := peerid.New(netip.MustParseAddr("9.9.9.9"), 2)

	err := lk.PutBlock(bl2, a)
	require.NoError(t, err)
	err = lk.PutBlock(bl2, b)
	require.NoError(t, err)
	err = lk.PutBlock(bl31, a)
	require.NoError(t, err)
	err = lk.PutBlock(bl32, b)
	require.NoError(t, err)

	id, err := lk.Leash(a)
	require.NoError(t, err)
	assert.Equal(t, bl31.BlockID(), id)

	id, err = lk.Leash(b)
	require.NoError(t, err)
	assert.Equal(t, bl32.BlockID(), id)

	// forkA, err := lk.Fork(a)
	// require.NoError(t, err)
	// forkB, err := lk.Fork(b)
	// require.NoError(t, err)
}

func TestLastBlockIDs(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)

	bl2 := createNthBlock(t, id1, 2)
	bl31 := createNthBlock(t, bl2.BlockID(), 31)
	bl32 := createNthBlock(t, bl2.BlockID(), 32)
	bl41 := createNthBlock(t, bl31.BlockID(), 41)
	bl42 := createNthBlock(t, bl32.BlockID(), 42)
	bl43 := createNthBlock(t, bl32.BlockID(), 43)

	a := peerid.New(netip.MustParseAddr("8.8.8.8"), 1)
	b := peerid.New(netip.MustParseAddr("9.9.9.9"), 2)

	err := lk.PutBlock(bl2, a)
	require.NoError(t, err)

	err = lk.PutBlock(bl31, a)
	require.NoError(t, err)

	err = lk.PutBlock(bl32, b)
	require.NoError(t, err)

	err = lk.PutBlock(bl41, a)
	require.NoError(t, err)

	err = lk.PutBlock(bl42, b)
	require.NoError(t, err)

	err = lk.PutBlock(bl43, b)
	require.NoError(t, err)

	h1 := Head{ID: 1, BlockID: bl41.BlockID()}
	h2 := Head{ID: 2, BlockID: bl42.BlockID()}
	h3 := Head{ID: 3, BlockID: bl43.BlockID()}
	heads, err := lk.Heads()
	require.NoError(t, err)
	assert.Equal(t, 3, len(heads))
	assert.ElementsMatch(t, []Head{h1, h2, h3}, heads)

	ids, err := lk.LastIDs(bl41.BlockID(), 100)
	require.NoError(t, err)
	assert.Equal(t, 4, len(ids))
	assert.ElementsMatch(t, []proto.BlockID{bl41.BlockID(), bl31.BlockID(), bl2.BlockID(), id1}, ids)

	ids, err = lk.LastIDs(bl42.BlockID(), 100)
	require.NoError(t, err)
	assert.Equal(t, 4, len(ids))
	assert.ElementsMatch(t, []proto.BlockID{bl42.BlockID(), bl32.BlockID(), bl2.BlockID(), id1}, ids)

	ids, err = lk.LastIDs(bl43.BlockID(), 100)
	require.NoError(t, err)
	assert.Equal(t, 4, len(ids))
	assert.ElementsMatch(t, []proto.BlockID{bl43.BlockID(), bl32.BlockID(), bl2.BlockID(), id1}, ids)

	fakeBlock := createNthBlock(t, bl42.BlockID(), 52)
	ids, err = lk.LastIDs(fakeBlock.BlockID(), 100)
	require.ErrorIs(t, err, leveldb.ErrNotFound)
	assert.Equal(t, 0, len(ids))
}

func createTestLinkageAndGenesisID(t testing.TB) (*Linkage, proto.BlockID) {
	genesis := settings.MustTestNetSettings().Genesis
	dr, err := NewLinkage(t.TempDir(), proto.TestNetScheme, genesis, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	return dr, genesis.BlockID()
}

func testID(t testing.TB, s string) proto.BlockID {
	d, err := crypto.FastHash([]byte(s))
	require.NoError(t, err)
	return proto.NewBlockIDFromDigest(d)
}

func createNthBlock(t testing.TB, prev proto.BlockID, n int) *proto.Block {
	const tsStep uint64 = 10000
	id := testID(t, fmt.Sprintf("BLOCK%d", n))
	return &proto.Block{
		Version:            proto.ProtobufBlockVersion,
		Timestamp:          tsStep * uint64(n),
		Parent:             prev,
		BaseTarget:         12345,
		GeneratorPublicKey: crypto.PublicKey{},
		ID:                 id,
	}
}

func TestLeashesOfPeersOnSameAddress(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)
	bl2 := createNthBlock(t, id1, 2)
	bl31 := createNthBlock(t, bl2.BlockID(), 31)
	bl32 := createNthBlock(t, bl2.BlockID(), 32)

	// Two nodes on the same address and one on another.
	addr := netip.MustParseAddr("8.8.8.8")
	a := peerid.New(addr, 1)
	b := peerid.New(addr, 2)
	c := peerid.New(netip.MustParseAddr("9.9.9.9"), 1)
	for _, p := range []peerid.ID{a, b, c} {
		require.NoError(t, lk.PutBlock(bl2, p))
	}
	require.NoError(t, lk.PutBlock(bl31, a))
	require.NoError(t, lk.PutBlock(bl32, b))
	require.NoError(t, lk.PutBlock(bl32, c))

	// The nodes on the same address have their own leashes.
	id, err := lk.Leash(a)
	require.NoError(t, err)
	assert.Equal(t, bl31.BlockID(), id)
	id, err = lk.Leash(b)
	require.NoError(t, err)
	assert.Equal(t, bl32.BlockID(), id)

	leashed, err := lk.LeashedPeers(addr)
	require.NoError(t, err)
	assert.Equal(t, []peerid.ID{a, b}, leashed)
	leashed, err = lk.LeashedPeers(netip.MustParseAddr("7.7.7.7"))
	require.NoError(t, err)
	assert.Empty(t, leashed)

	peersOf := func(forks []Fork) [][]peerid.ID {
		r := make([][]peerid.ID, len(forks))
		for i, f := range forks {
			r[i] = f.Peers
		}
		return r
	}
	// No filter: both forks with all their peers.
	forks, err := lk.Forks(LookupPeers{})
	require.NoError(t, err)
	assert.ElementsMatch(t, [][]peerid.ID{{a}, {b, c}}, peersOf(forks))
	// The address selects all peers on it.
	forks, err = lk.Forks(LookupPeers{Addrs: map[netip.Addr]struct{}{addr: {}}})
	require.NoError(t, err)
	assert.ElementsMatch(t, [][]peerid.ID{{a}, {b}}, peersOf(forks))
	// The ID selects the single peer.
	forks, err = lk.Forks(LookupPeers{IDs: map[peerid.ID]struct{}{b: {}}})
	require.NoError(t, err)
	assert.ElementsMatch(t, [][]peerid.ID{{b}}, peersOf(forks))
	// Nothing passes the filter.
	forks, err = lk.Forks(LookupPeers{IDs: map[peerid.ID]struct{}{peerid.New(addr, 3): {}}})
	require.NoError(t, err)
	assert.Empty(t, forks)

	fork, err := lk.Fork(a)
	require.NoError(t, err)
	assert.Equal(t, bl31.BlockID(), fork.HeadBlock)
	assert.Equal(t, []peerid.ID{a}, fork.Peers)
}

func TestInheritLeash(t *testing.T) {
	lk, id1 := createTestLinkageAndGenesisID(t)
	bl2 := createNthBlock(t, id1, 2)
	bl3 := createNthBlock(t, bl2.BlockID(), 3)

	addr := netip.MustParseAddr("8.8.8.8")
	old1 := peerid.New(addr, 1)
	old2 := peerid.New(addr, 2)
	live := peerid.New(addr, 3)
	other := peerid.New(netip.MustParseAddr("9.9.9.9"), 1)
	require.NoError(t, lk.PutBlock(bl2, old1))
	require.NoError(t, lk.PutBlock(bl2, old2))
	require.NoError(t, lk.PutBlock(bl3, old2))
	require.NoError(t, lk.PutBlock(bl2, live))
	require.NoError(t, lk.PutBlock(bl3, live))
	require.NoError(t, lk.PutBlock(bl3, other))
	connected := map[peerid.ID]struct{}{live: {}, other: {}}

	// The peer with a leash keeps it.
	inherited, err := lk.InheritLeash(old1, connected)
	require.NoError(t, err)
	assert.False(t, inherited)

	// A new peer takes the best leash of disconnected peers on its address.
	fresh := peerid.New(addr, 4)
	inherited, err = lk.InheritLeash(fresh, connected)
	require.NoError(t, err)
	assert.True(t, inherited)
	id, err := lk.Leash(fresh)
	require.NoError(t, err)
	assert.Equal(t, bl3.BlockID(), id)
	ok, err := lk.HasLeash(old2)
	require.NoError(t, err)
	assert.False(t, ok, "the leash was moved, not copied")
	connected[fresh] = struct{}{}

	// The next new peer takes the remaining one.
	fresh2 := peerid.New(addr, 5)
	inherited, err = lk.InheritLeash(fresh2, connected)
	require.NoError(t, err)
	assert.True(t, inherited)
	id, err = lk.Leash(fresh2)
	require.NoError(t, err)
	assert.Equal(t, bl2.BlockID(), id)
	connected[fresh2] = struct{}{}

	// Leashes of connected peers and of peers on other addresses are never taken.
	fresh3 := peerid.New(addr, 6)
	inherited, err = lk.InheritLeash(fresh3, connected)
	require.NoError(t, err)
	assert.False(t, inherited)
	delete(connected, other)
	inherited, err = lk.InheritLeash(fresh3, connected)
	require.NoError(t, err)
	assert.False(t, inherited)
	id, err = lk.Leash(fresh3)
	require.NoError(t, err)
	assert.Equal(t, id1, id, "unleashed peer starts from genesis")
}

func TestLegacyLeashesMigration(t *testing.T) {
	path := t.TempDir()
	genesis := settings.MustTestNetSettings().Genesis
	logger := slog.New(slog.DiscardHandler)
	lk, err := NewLinkage(path, proto.TestNetScheme, genesis, logger)
	require.NoError(t, err)
	bl2 := createNthBlock(t, genesis.BlockID(), 2)
	current := peerid.New(netip.MustParseAddr("7.7.7.7"), 77)
	require.NoError(t, lk.PutBlock(bl2, current))

	// Leashes of previous versions are keyed by the prefix and 4 bytes of IPv4 address.
	require.NoError(t, lk.st.db.Put([]byte{leashPrefix, 8, 8, 8, 8}, bl2.BlockID().Bytes(), nil))
	require.NoError(t, lk.st.db.Put([]byte{leashPrefix, 9, 9, 9, 9}, genesis.BlockID().Bytes(), nil))
	// A key of unknown size is dropped.
	require.NoError(t, lk.st.db.Put(append([]byte{leashPrefix}, make([]byte, 16)...), bl2.BlockID().Bytes(), nil))
	lk.Close()

	lk, err = NewLinkage(path, proto.TestNetScheme, genesis, logger)
	require.NoError(t, err)
	defer lk.Close()
	leashes, err := lk.Leashes()
	require.NoError(t, err)
	legacy8 := peerid.New(netip.MustParseAddr("8.8.8.8"), 0)
	legacy9 := peerid.New(netip.MustParseAddr("9.9.9.9"), 0)
	assert.ElementsMatch(t, []Leash{
		{Peer: current, BlockID: bl2.BlockID()},
		{Peer: legacy8, BlockID: bl2.BlockID()},
		{Peer: legacy9, BlockID: genesis.BlockID()},
	}, leashes)

	// The first peer connected from the address takes over the converted leash.
	node := peerid.New(netip.MustParseAddr("8.8.8.8"), 12345)
	inherited, err := lk.InheritLeash(node, map[peerid.ID]struct{}{node: {}})
	require.NoError(t, err)
	assert.True(t, inherited)
	id, err := lk.Leash(node)
	require.NoError(t, err)
	assert.Equal(t, bl2.BlockID(), id)
	ok, err := lk.HasLeash(legacy8)
	require.NoError(t, err)
	assert.False(t, ok)
}
