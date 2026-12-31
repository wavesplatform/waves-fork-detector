package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wavesplatform/gowaves/pkg/crypto"
	"github.com/wavesplatform/gowaves/pkg/proto"
	"github.com/wavesplatform/gowaves/pkg/settings"

	"github.com/alexeykiselev/waves-fork-detector/chains"
	"github.com/alexeykiselev/waves-fork-detector/peerid"
	"github.com/alexeykiselev/waves-fork-detector/peers"
)

type testConnection struct {
	handshake proto.Handshake
	remote    netip.AddrPort
}

func (c *testConnection) Send(proto.Message)             {}
func (c *testConnection) Handshake() proto.Handshake     { return c.handshake }
func (c *testConnection) RemoteAddrPort() netip.AddrPort { return c.remote }
func (c *testConnection) Outgoing() bool                 { return false }
func (c *testConnection) Close()                         {}

func testBlock(t *testing.T, prev proto.BlockID, n int) *proto.Block {
	const tsStep uint64 = 10000
	d, err := crypto.FastHash(fmt.Appendf(nil, "BLOCK%d", n))
	require.NoError(t, err)
	return &proto.Block{
		Version:    proto.ProtobufBlockVersion,
		Timestamp:  tsStep * uint64(n),
		Parent:     prev,
		BaseTarget: 12345,
		ID:         proto.NewBlockIDFromDigest(d),
	}
}

type testAPI struct {
	api *API
	reg *peers.Registry
	// Peers a and b are on the same address, a is on its own fork. Peer c is on another address on the fork of b.
	a, b, c      peerid.ID
	connA        peers.Connection
	forkA, forkB proto.BlockID
}

func newTestAPI(t *testing.T) *testAPI {
	logger := slog.New(slog.DiscardHandler)
	reg, err := peers.NewRegistry(proto.TestNetScheme, proto.TCPAddr{},
		[]proto.Version{proto.NewVersion(1, 5, 0)}, t.TempDir(), logger)
	require.NoError(t, err)
	genesis := settings.MustTestNetSettings().Genesis
	linkage, err := chains.NewLinkage(t.TempDir(), proto.TestNetScheme, genesis, logger)
	require.NoError(t, err)
	t.Cleanup(func() {
		linkage.Close()
		require.NoError(t, reg.Close())
	})

	r := &testAPI{reg: reg}
	register := func(remote string, nonce uint64) peerid.ID {
		conn := &testConnection{
			handshake: proto.Handshake{
				AppName: "wavesT", Version: proto.NewVersion(1, 5, 0), NodeName: fmt.Sprintf("node%d", nonce),
				NodeNonce: nonce,
			},
			remote: netip.MustParseAddrPort(remote),
		}
		id, rErr := reg.RegisterPeer(conn)
		require.NoError(t, rErr)
		if r.connA == nil {
			r.connA = conn
		}
		return id
	}
	r.a = register("8.8.8.8:50001", 1)
	r.b = register("8.8.8.8:50002", 2)
	r.c = register("9.9.9.9:50001", 1)

	bl2 := testBlock(t, genesis.BlockID(), 2)
	bl31 := testBlock(t, bl2.BlockID(), 31)
	bl32 := testBlock(t, bl2.BlockID(), 32)
	bl42 := testBlock(t, bl32.BlockID(), 42)
	for _, id := range []peerid.ID{r.a, r.b, r.c} {
		require.NoError(t, linkage.PutBlock(bl2, id))
	}
	require.NoError(t, linkage.PutBlock(bl31, r.a))
	for _, id := range []peerid.ID{r.b, r.c} {
		require.NoError(t, linkage.PutBlock(bl32, id))
		require.NoError(t, linkage.PutBlock(bl42, id))
	}
	r.forkA, r.forkB = bl31.BlockID(), bl42.BlockID()

	r.api, err = NewAPI(reg, linkage, "127.0.0.1:0", logger)
	require.NoError(t, err)
	return r
}

// get performs the request and decodes the JSON response into v if the status is OK.
func (a *testAPI) get(t *testing.T, path string, v any) int {
	rec := httptest.NewRecorder()
	a.api.srv.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api"+path, nil))
	if rec.Code == http.StatusOK && v != nil {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), v), "body: %s", rec.Body.String())
	}
	return rec.Code
}

func forkPeers(forks []chains.Fork) map[proto.BlockID][]peerid.ID {
	m := make(map[proto.BlockID][]peerid.ID, len(forks))
	for _, f := range forks {
		m[f.HeadBlock] = f.Peers
	}
	return m
}

func TestForkOfPeerAndAddress(t *testing.T) {
	a := newTestAPI(t)

	// Peer ID selects the single peer, the response is the fork.
	var fork chains.Fork
	require.Equal(t, http.StatusOK, a.get(t, "/fork/8.8.8.8-1", &fork))
	assert.Equal(t, a.forkA, fork.HeadBlock)
	assert.Equal(t, []peerid.ID{a.a}, fork.Peers)
	assert.False(t, fork.Longest)
	require.Equal(t, http.StatusOK, a.get(t, "/fork/8.8.8.8-2", &fork))
	assert.Equal(t, a.forkB, fork.HeadBlock)
	assert.Equal(t, []peerid.ID{a.b, a.c}, fork.Peers)
	assert.True(t, fork.Longest)

	// IP address selects all peers on it, the response is the list of their forks.
	var forks []chains.Fork
	require.Equal(t, http.StatusOK, a.get(t, "/fork/8.8.8.8", &forks))
	assert.Equal(t, map[proto.BlockID][]peerid.ID{a.forkA: {a.a}, a.forkB: {a.b, a.c}}, forkPeers(forks))
	require.Equal(t, http.StatusOK, a.get(t, "/fork/9.9.9.9", &forks))
	assert.Equal(t, map[proto.BlockID][]peerid.ID{a.forkB: {a.b, a.c}}, forkPeers(forks))

	assert.Equal(t, http.StatusNotFound, a.get(t, "/fork/7.7.7.7", nil))
	assert.Equal(t, http.StatusNotFound, a.get(t, "/fork/8.8.8.8-3", nil))
	assert.Equal(t, http.StatusBadRequest, a.get(t, "/fork/peer", nil))
	assert.Equal(t, http.StatusBadRequest, a.get(t, "/fork/8.8.8.8-x", nil))
}

func TestForkGeneratorsOfPeerAndAddress(t *testing.T) {
	a := newTestAPI(t)

	var generators []chains.GeneratorStats
	require.Equal(t, http.StatusOK, a.get(t, "/fork/8.8.8.8-1/generators/0", &generators))
	require.Len(t, generators, 1)
	assert.Equal(t, 1, generators[0].Blocks) // The fork of the peer is one block long.
	require.Equal(t, http.StatusOK, a.get(t, "/fork/8.8.8.8-2/generators/3", &generators))
	require.Len(t, generators, 1)
	assert.Equal(t, 3, generators[0].Blocks)

	// The address is accepted while all peers on it are on the same fork.
	require.Equal(t, http.StatusOK, a.get(t, "/fork/9.9.9.9/generators/2", &generators))
	assert.Equal(t, http.StatusConflict, a.get(t, "/fork/8.8.8.8/generators/2", nil))
	assert.Equal(t, http.StatusNotFound, a.get(t, "/fork/7.7.7.7/generators/2", nil))
	assert.Equal(t, http.StatusBadRequest, a.get(t, "/fork/8.8.8.8-1/generators/x", nil))
}

func TestForksFilter(t *testing.T) {
	a := newTestAPI(t)
	for _, path := range []string{"/forks", "/active-forks"} {
		var forks []chains.Fork
		require.Equal(t, http.StatusOK, a.get(t, path, &forks))
		assert.Equal(t, map[proto.BlockID][]peerid.ID{a.forkA: {a.a}, a.forkB: {a.b, a.c}}, forkPeers(forks), path)

		require.Equal(t, http.StatusOK, a.get(t, path+"?peers=8.8.8.8", &forks))
		assert.Equal(t, map[proto.BlockID][]peerid.ID{a.forkA: {a.a}, a.forkB: {a.b}}, forkPeers(forks), path)

		require.Equal(t, http.StatusOK, a.get(t, path+"?peers=8.8.8.8-2,%209.9.9.9", &forks))
		assert.Equal(t, map[proto.BlockID][]peerid.ID{a.forkB: {a.b, a.c}}, forkPeers(forks), path)

		require.Equal(t, http.StatusOK, a.get(t, path+"?peers=7.7.7.7", &forks))
		assert.Empty(t, forks, path)

		assert.Equal(t, http.StatusBadRequest, a.get(t, path+"?peers=8.8.8.8-", nil), path)
	}
}

func TestLongest(t *testing.T) {
	a := newTestAPI(t)

	// Without a filter, returns the global longest chain across all known nodes.
	var fork chains.Fork
	require.Equal(t, http.StatusOK, a.get(t, "/longest", &fork))
	assert.True(t, fork.Longest)
	assert.Equal(t, a.forkB, fork.HeadBlock)
	assert.ElementsMatch(t, []peerid.ID{a.b, a.c}, fork.Peers)
	assert.Equal(t, fork.HeadBlock, fork.LastCommonBlock)
	assert.Zero(t, fork.Length)

	var unfiltered chains.Fork
	require.Equal(t, http.StatusOK, a.get(t, "/longest?peers=", &unfiltered))
	assert.Equal(t, fork, unfiltered)

	// Peer a disconnects; /longest still includes all known nodes (not just connected ones).
	require.NoError(t, a.reg.UnregisterConnection(a.connA))
	require.Equal(t, http.StatusOK, a.get(t, "/longest?peers=8.8.8.8-1", &fork))
	assert.True(t, fork.Longest)
	assert.Equal(t, a.forkA, fork.HeadBlock)
	assert.Equal(t, []peerid.ID{a.a}, fork.Peers)

	require.Equal(t, http.StatusOK, a.get(t, "/longest?peers=8.8.8.8", &fork))
	assert.True(t, fork.Longest)
	assert.Equal(t, a.forkB, fork.HeadBlock)
	assert.Equal(t, []peerid.ID{a.b}, fork.Peers)

	require.Equal(t, http.StatusOK, a.get(t, "/longest?peers=8.8.8.8-2,%209.9.9.9", &fork))
	assert.True(t, fork.Longest)
	assert.Equal(t, a.forkB, fork.HeadBlock)
	assert.ElementsMatch(t, []peerid.ID{a.b, a.c}, fork.Peers)

	assert.Equal(t, http.StatusNotFound, a.get(t, "/longest?peers=7.7.7.7", nil))
	assert.Equal(t, http.StatusBadRequest, a.get(t, "/longest?peers=8.8.8.8-", nil))
}

func TestLongestEmpty(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	reg, err := peers.NewRegistry(proto.TestNetScheme, proto.TCPAddr{},
		[]proto.Version{proto.NewVersion(1, 5, 0)}, t.TempDir(), logger)
	require.NoError(t, err)
	genesis := settings.MustTestNetSettings().Genesis
	linkage, err := chains.NewLinkage(t.TempDir(), proto.TestNetScheme, genesis, logger)
	require.NoError(t, err)
	t.Cleanup(func() {
		linkage.Close()
		require.NoError(t, reg.Close())
	})
	a, err := NewAPI(reg, linkage, "127.0.0.1:0", logger)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	a.srv.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/longest", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestActiveForksOfConnectedPeersOnly(t *testing.T) {
	a := newTestAPI(t)
	// Peer a disconnects, its fork is not active anymore, but it is still known.
	require.NoError(t, a.reg.UnregisterConnection(a.connA))
	var forks []chains.Fork
	require.Equal(t, http.StatusOK, a.get(t, "/active-forks", &forks))
	assert.Equal(t, map[proto.BlockID][]peerid.ID{a.forkB: {a.b, a.c}}, forkPeers(forks))
	require.Equal(t, http.StatusOK, a.get(t, "/active-forks?peers=8.8.8.8-1", &forks))
	assert.Empty(t, forks)
	require.Equal(t, http.StatusOK, a.get(t, "/forks", &forks))
	assert.Len(t, forks, 2)
}

func TestPeersOnAddress(t *testing.T) {
	a := newTestAPI(t)
	ids := func(ps []map[string]any) []string {
		r := make([]string, len(ps))
		for i, p := range ps {
			r[i], _ = p["id"].(string)
		}
		return r
	}
	var ps []map[string]any
	require.Equal(t, http.StatusOK, a.get(t, "/peers/8.8.8.8", &ps))
	assert.ElementsMatch(t, []string{"8.8.8.8-1", "8.8.8.8-2"}, ids(ps))
	require.Equal(t, http.StatusOK, a.get(t, "/peers/8.8.8.8-2", &ps))
	assert.Equal(t, []string{"8.8.8.8-2"}, ids(ps))
	require.Equal(t, http.StatusOK, a.get(t, "/peers/7.7.7.7", &ps))
	assert.Empty(t, ps)
	assert.Equal(t, http.StatusBadRequest, a.get(t, "/peers/unknown", nil))

	require.Equal(t, http.StatusOK, a.get(t, "/peers/all", &ps))
	assert.ElementsMatch(t, []string{"8.8.8.8-1", "8.8.8.8-2", "9.9.9.9-1"}, ids(ps))
	require.Equal(t, http.StatusOK, a.get(t, "/connections", &ps))
	assert.ElementsMatch(t, []string{"8.8.8.8-1", "8.8.8.8-2", "9.9.9.9-1"}, ids(ps))

	var leashes []leashInfo
	require.Equal(t, http.StatusOK, a.get(t, "/leashes", &leashes))
	byBlock := make(map[string][]string, len(leashes))
	for _, l := range leashes {
		byBlock[l.BlockID] = l.Peers
	}
	assert.Equal(t, map[string][]string{
		a.forkA.String(): {"8.8.8.8-1"}, a.forkB.String(): {"8.8.8.8-2", "9.9.9.9-1"},
	}, byBlock)

	var st status
	require.Equal(t, http.StatusOK, a.get(t, "/status", &st))
	assert.Equal(t, 3, st.AllPeersCount)
	assert.Equal(t, 3, st.ConnectedPeersCount)
	assert.Zero(t, st.AddressesCount)
	var addresses []peers.Address
	require.Equal(t, http.StatusOK, a.get(t, "/addresses", &addresses))
	assert.Empty(t, addresses)
}
