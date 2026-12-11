package peerid_test

import (
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

func TestBinaryRoundTrip(t *testing.T) {
	id := peerid.New(netip.MustParseAddr("10.1.2.3"), 0x0102030405060708)
	b := id.Bytes()
	assert.Equal(t, []byte{10, 1, 2, 3, 1, 2, 3, 4, 5, 6, 7, 8}, b)
	assert.Equal(t, []byte{10, 1, 2, 3}, peerid.AddrPrefix(id.Addr))

	restored, err := peerid.FromBytes(b)
	require.NoError(t, err)
	assert.Equal(t, id, restored)

	_, err = peerid.FromBytes(b[:4])
	require.Error(t, err)
}

func TestTextRoundTrip(t *testing.T) {
	id := peerid.New(netip.MustParseAddr("159.69.126.149"), 325196)
	assert.Equal(t, "159.69.126.149-325196", id.String())

	parsed, err := peerid.Parse("159.69.126.149-325196")
	require.NoError(t, err)
	assert.Equal(t, id, parsed)

	maxNonce, err := peerid.Parse("1.2.3.4-18446744073709551615")
	require.NoError(t, err)
	assert.Equal(t, uint64(18446744073709551615), maxNonce.Nonce)

	for _, s := range []string{"", "1.2.3.4", "1.2.3.4-", "1.2.3.4-x", "1.2.3.4--1", "::1-5", "host-5"} {
		_, err = peerid.Parse(s)
		require.Error(t, err, "%q", s)
	}
}

func TestJSON(t *testing.T) {
	id := peerid.New(netip.MustParseAddr("10.0.0.1"), 42)
	b, err := json.Marshal(map[string]any{"peer": id, "peers": []peerid.ID{id}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"peer":"10.0.0.1-42","peers":["10.0.0.1-42"]}`, string(b))

	var restored peerid.ID
	require.NoError(t, json.Unmarshal([]byte(`"10.0.0.1-42"`), &restored))
	assert.Equal(t, id, restored)
}

func TestMappedAddress(t *testing.T) {
	id := peerid.New(netip.MustParseAddr("::ffff:10.0.0.1"), 1)
	assert.True(t, id.IsValid())
	assert.Equal(t, "10.0.0.1-1", id.String())
	assert.False(t, peerid.New(netip.MustParseAddr("::1"), 1).IsValid())
	assert.Equal(t, peerid.New(netip.MustParseAddr("10.0.0.1"), 1), id)
}
