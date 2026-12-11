package peers

import (
	"encoding/json"
	"math/big"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wavesplatform/gowaves/pkg/proto"
)

func TestPeerNodeString(t *testing.T) {
	for _, test := range []struct {
		ap      string
		nonce   uint64
		name    string
		version proto.Version
		state   State
		exp     string
	}{
		{"1.2.3.4:1234", 1234567890, "wavesT", proto.NewVersion(0, 16, 0),
			PeerUnknown, "1.2.3.4:1234-1234567890 'wavesT' v0.16.0 (Unknown; 0)"},
		{"0.0.0.0:5678", 9876543210, "wavesW", proto.NewVersion(0, 15, 0),
			PeerHostile, "0.0.0.0:5678-9876543210 'wavesW' v0.15.0 (Hostile; 0)"},
		{"127.0.0.1:6666", 0, "", proto.Version{}, PeerHostile, "127.0.0.1:6666-0 '' v0.0.0 (Hostile; 0)"},
		{"0.0.0.0:0", 0, "", proto.Version{}, PeerConnected, "0.0.0.0:0-0 '' v0.0.0 (Connected; 0)"},
	} {
		pn := Peer{
			AddressPort: netip.MustParseAddrPort(test.ap),
			Nonce:       test.nonce,
			Name:        test.name,
			Version:     test.version,
			State:       test.state,
		}
		assert.Equal(t, test.exp, pn.String())
	}
}

func TestToTCPAddr(t *testing.T) {
	for _, test := range []string{
		"1.2.3.4:1234", "0.0.0.0:5678", "127.0.0.1:6666", "0.0.0.0:0",
	} {
		p := Peer{AddressPort: netip.MustParseAddrPort(test)}
		assert.Equal(t, test, p.TCPAddr().String())
	}
}

func TestPeerJSON(t *testing.T) {
	ps := []Peer{{
		AddressPort: netip.MustParseAddrPort("1.2.3.4:6868"),
		Nonce:       325196,
		Name:        "node",
		Version:     proto.NewVersion(1, 5, 0),
		State:       PeerConnected,
		Score:       big.NewInt(42),
	}}
	data, err := json.Marshal(ps)
	require.NoError(t, err)
	var decoded []map[string]any
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Len(t, decoded, 1)
	assert.Equal(t, "1.2.3.4-325196", decoded[0]["id"])
	assert.Equal(t, "1.2.3.4:6868", decoded[0]["address"])
	assert.InDelta(t, 325196, decoded[0]["nonce"], 0)
	assert.Equal(t, "node", decoded[0]["name"])
	assert.NotContains(t, decoded[0], "next_attempt")
}
