// Package peerid defines the identifier of a peer.
package peerid

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

const (
	addrSize  = 4
	nonceSize = 8
	// Size is the size of the binary representation of ID.
	Size = addrSize + nonceSize

	separator = "-"
)

// ID identifies a peer by its IPv4 address and the nonce from its handshake. The address alone is not enough,
// because many nodes can work on the same address, e.g. behind NAT.
//
// ID is comparable and can be used as a key of a map. The text form of ID is "address-nonce",
// for example "10.0.0.1-12345".
type ID struct {
	Addr  netip.Addr
	Nonce uint64
}

// New creates ID from the address and nonce. IPv4-mapped IPv6 address is converted to IPv4.
func New(addr netip.Addr, nonce uint64) ID {
	return ID{Addr: addr.Unmap(), Nonce: nonce}
}

// IsValid reports whether the ID has an IPv4 address.
func (id ID) IsValid() bool {
	return id.Addr.Is4()
}

// Bytes returns the binary representation of ID: 4 bytes of IPv4 address followed by 8 bytes of big-endian nonce.
// It panics if the ID is not valid.
func (id ID) Bytes() []byte {
	return id.AppendTo(make([]byte, 0, Size))
}

// AppendTo appends the binary representation of ID to the given slice. It panics if the ID is not valid.
func (id ID) AppendTo(b []byte) []byte {
	if !id.IsValid() {
		panic("peerid: not an IPv4 address")
	}
	a := id.Addr.As4()
	b = append(b, a[:]...)
	return binary.BigEndian.AppendUint64(b, id.Nonce)
}

// AddrPrefix returns the common prefix of the binary representations of all identifiers on the given IPv4 address.
// It panics if the address is not IPv4.
func AddrPrefix(addr netip.Addr) []byte {
	addr = addr.Unmap()
	if !addr.Is4() {
		panic("peerid: not an IPv4 address")
	}
	a := addr.As4()
	return a[:]
}

// FromBytes restores ID from its binary representation.
func FromBytes(data []byte) (ID, error) {
	if l := len(data); l != Size {
		return ID{}, fmt.Errorf("invalid size %d of peer ID", l)
	}
	return ID{
		Addr:  netip.AddrFrom4([addrSize]byte(data[:addrSize])),
		Nonce: binary.BigEndian.Uint64(data[addrSize:]),
	}, nil
}

// String returns the text form of ID: "address-nonce".
func (id ID) String() string {
	return id.Addr.String() + separator + strconv.FormatUint(id.Nonce, 10)
}

// Parse parses the text form of ID produced by String.
func Parse(s string) (ID, error) {
	a, n, ok := strings.Cut(s, separator)
	if !ok {
		return ID{}, errors.New("invalid peer ID: no nonce")
	}
	addr, err := netip.ParseAddr(a)
	if err != nil {
		return ID{}, fmt.Errorf("invalid peer ID: %w", err)
	}
	if !addr.Is4() {
		return ID{}, errors.New("invalid peer ID: not an IPv4 address")
	}
	nonce, err := strconv.ParseUint(n, 10, 64)
	if err != nil {
		return ID{}, fmt.Errorf("invalid peer ID: invalid nonce: %w", err)
	}
	return ID{Addr: addr, Nonce: nonce}, nil
}

// MarshalText implements encoding.TextMarshaler, so ID is a string in JSON.
func (id ID) MarshalText() ([]byte, error) {
	return []byte(id.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (id *ID) UnmarshalText(text []byte) error {
	v, err := Parse(string(text))
	if err != nil {
		return err
	}
	*id = v
	return nil
}
