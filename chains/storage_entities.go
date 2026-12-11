package chains

import (
	"encoding/binary"
	"fmt"
	"math/big"
	"net"
	"net/netip"

	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

func idKeyBytes(prefix byte, id proto.BlockID) []byte {
	idBytes := id.Bytes()
	buf := make([]byte, prefixSize+len(idBytes))
	buf[0] = prefix
	copy(buf[prefixSize:], idBytes)
	return buf
}

func numKeyBytes(prefix byte, num uint64) []byte {
	buf := make([]byte, prefixSize+uint64Size)
	buf[0] = prefix
	binary.BigEndian.PutUint64(buf[prefixSize:], num)
	return buf
}

func numKeyFromBytes(data []byte) (byte, uint64) {
	if l := len(data); l != prefixSize+uint64Size {
		panic(fmt.Sprintf("invalid size %d of block key", l))
	}
	return data[0], binary.BigEndian.Uint64(data[prefixSize:])
}

// legacyLeashKeySize is the size of the key of a leash stored by previous versions, the key contains only
// IPv4 address of the peer.
const legacyLeashKeySize = prefixSize + net.IPv4len

// leashKeyBytes returns the key of the leash of the peer: the prefix followed by the binary peer ID.
func leashKeyBytes(peer peerid.ID) []byte {
	buf := make([]byte, prefixSize, prefixSize+peerid.Size)
	buf[0] = leashPrefix
	return peer.AppendTo(buf)
}

// leashAddrPrefix returns the common prefix of the keys of leashes of all peers on the given address.
func leashAddrPrefix(addr netip.Addr) []byte {
	return append([]byte{leashPrefix}, peerid.AddrPrefix(addr)...)
}

func leashKeyToPeer(data []byte) (peerid.ID, error) {
	if len(data) != prefixSize+peerid.Size || data[0] != leashPrefix {
		return peerid.ID{}, fmt.Errorf("invalid leash key of size %d", len(data))
	}
	return peerid.FromBytes(data[prefixSize:])
}

type block struct {
	Height    uint32   `cbor:"0,keyasint"`
	Timestamp uint64   `cbor:"1,keyasint"`
	Score     *big.Int `cbor:"2,keyasint"`
	ID        []byte   `cbor:"3,keyasint"`
	Parent    []byte   `cbor:"4,keyasint"`
	Generator []byte   `cbor:"5,keyasint"`
}

func newBlock(scheme proto.Scheme, b *proto.Block, height uint32, parentScore *big.Int) (block, error) {
	ga, err := proto.NewAddressFromPublicKey(scheme, b.GeneratorPublicKey)
	if err != nil {
		return block{}, fmt.Errorf("failed to create new block: %w", err)
	}
	return block{
		Height:    height,
		Timestamp: b.Timestamp,
		Score:     calculateCumulativeScore(parentScore, b.BaseTarget),
		ID:        b.BlockID().Bytes(),
		Parent:    b.Parent.Bytes(),
		Generator: ga.Bytes(),
	}, nil
}

type link struct {
	Height  uint32   `cbor:"0,keyasint"`
	BlockID []byte   `cbor:"1,keyasint"`
	Parents []uint64 `cbor:"2,keyasint"`
}
