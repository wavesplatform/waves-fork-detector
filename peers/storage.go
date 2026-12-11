package peers

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/fxamacker/cbor/v2"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/util"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

// The storage keeps two kinds of records.
//
// Addresses are the places to connect to: seeds and the addresses received from other nodes. Nothing but
// the address and port is known about an address before the first handshake, so the key of an address record is
// the prefix followed by 4 bytes of IPv4 address and 2 bytes of big-endian port.
//
// Peers are the nodes that sent a handshake at least once. The key of a peer record is the prefix followed by
// the binary peer ID: 4 bytes of IPv4 address and 8 bytes of big-endian nonce. The address goes first, so all
// the peers on the same address are stored together.
//
// Previous versions stored a single record per IPv4 address under the key of 4 bytes of the address without
// a prefix. Such records are converted on opening of the storage, see migrate.
const (
	storagePath = "peers"

	addressPrefix byte = 1
	peerPrefix    byte = 2

	prefixSize     = 1
	ipSize         = 4
	portSize       = 2
	addressKeySize = prefixSize + ipSize + portSize
	peerKeySize    = prefixSize + peerid.Size
	legacyKeySize  = ipSize
)

func addressKey(ap netip.AddrPort) []byte {
	buf := make([]byte, prefixSize, addressKeySize)
	buf[0] = addressPrefix
	a := ap.Addr().As4()
	buf = append(buf, a[:]...)
	return binary.BigEndian.AppendUint16(buf, ap.Port())
}

func addressFromKey(data []byte) (netip.AddrPort, error) {
	if len(data) != addressKeySize || data[0] != addressPrefix {
		return netip.AddrPort{}, fmt.Errorf("invalid address key of size %d", len(data))
	}
	addr := netip.AddrFrom4([ipSize]byte(data[prefixSize : prefixSize+ipSize]))
	return netip.AddrPortFrom(addr, binary.BigEndian.Uint16(data[prefixSize+ipSize:])), nil
}

func peerKey(id peerid.ID) []byte {
	buf := make([]byte, prefixSize, peerKeySize)
	buf[0] = peerPrefix
	return id.AppendTo(buf)
}

func peerFromKey(data []byte) (peerid.ID, error) {
	if len(data) != peerKeySize || data[0] != peerPrefix {
		return peerid.ID{}, fmt.Errorf("invalid peer key of size %d", len(data))
	}
	return peerid.FromBytes(data[prefixSize:])
}

type addressValue struct {
	Version     string    `cbor:"0,keyasint"`
	State       State     `cbor:"1,keyasint"`
	NextAttempt time.Time `cbor:"2,keyasint"`
	LastSeen    time.Time `cbor:"3,keyasint"`
}

type peerValue struct {
	Port     uint16    `cbor:"0,keyasint"`
	Name     string    `cbor:"1,keyasint"`
	Version  string    `cbor:"2,keyasint"`
	State    State     `cbor:"3,keyasint"`
	Score    *big.Int  `cbor:"4,keyasint"`
	LastSeen time.Time `cbor:"5,keyasint"`
}

// legacyValue is the value of a record stored by previous versions.
type legacyValue struct {
	Port        uint16    `cbor:"0,keyasint"`
	Nonce       uint64    `cbor:"1,keyasint"`
	Name        string    `cbor:"2,keyasint"`
	Version     string    `cbor:"3,keyasint"`
	State       State     `cbor:"4,keyasint"`
	NextAttempt time.Time `cbor:"5,keyasint"`
	Score       *big.Int  `cbor:"6,keyasint"`
	LastSeen    time.Time `cbor:"7,keyasint"`
}

type storage struct {
	db *leveldb.DB
}

func newStorage(path string) (*storage, error) {
	db, err := leveldb.OpenFile(filepath.Clean(filepath.Join(path, storagePath)), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to open peers storage: %w", err)
	}
	s := &storage{db: db}
	if mErr := s.migrate(); mErr != nil {
		return nil, errors.Join(fmt.Errorf("failed to open peers storage: %w", mErr), db.Close())
	}
	return s, nil
}

func (s *storage) close() error {
	return s.db.Close()
}

// migrate converts the records stored by previous versions. A record of an address with known port becomes
// an address record. A record of a node that was connected at least once also becomes a peer record with
// the nonce stored in the old record.
func (s *storage) migrate() error {
	sn, err := s.db.GetSnapshot()
	if err != nil {
		return err
	}
	defer sn.Release()
	batch := new(leveldb.Batch)
	it := sn.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		key := it.Key()
		if len(key) != legacyKeySize {
			continue
		}
		addr := netip.AddrFrom4([ipSize]byte(key))
		var v legacyValue
		if umErr := cbor.Unmarshal(it.Value(), &v); umErr != nil {
			return fmt.Errorf("failed to convert record of '%s': %w", addr, umErr)
		}
		if v.Port != 0 {
			av := addressValue{Version: v.Version, State: v.State, NextAttempt: v.NextAttempt, LastSeen: v.LastSeen}
			b, mErr := cbor.Marshal(av)
			if mErr != nil {
				return fmt.Errorf("failed to convert record of '%s': %w", addr, mErr)
			}
			batch.Put(addressKey(netip.AddrPortFrom(addr, v.Port)), b)
		}
		if v.State == PeerConnected {
			pv := peerValue{
				Port: v.Port, Name: v.Name, Version: v.Version, State: v.State, Score: v.Score, LastSeen: v.LastSeen,
			}
			b, mErr := cbor.Marshal(pv)
			if mErr != nil {
				return fmt.Errorf("failed to convert record of '%s': %w", addr, mErr)
			}
			batch.Put(peerKey(peerid.New(addr, v.Nonce)), b)
		}
		batch.Delete(bytes.Clone(key))
	}
	if err = it.Error(); err != nil {
		return err
	}
	if batch.Len() == 0 {
		return nil
	}
	return s.db.Write(batch, nil)
}

func decodeAddress(ap netip.AddrPort, data []byte) (Address, error) {
	var v addressValue
	if err := cbor.Unmarshal(data, &v); err != nil {
		return Address{}, err
	}
	ver, err := proto.NewVersionFromString(v.Version)
	if err != nil {
		return Address{}, err
	}
	return Address{
		AddressPort: ap,
		Version:     ver,
		State:       v.State,
		NextAttempt: v.NextAttempt,
		LastSeen:    v.LastSeen,
	}, nil
}

func decodePeer(id peerid.ID, data []byte) (Peer, error) {
	var v peerValue
	if err := cbor.Unmarshal(data, &v); err != nil {
		return Peer{}, err
	}
	ver, err := proto.NewVersionFromString(v.Version)
	if err != nil {
		return Peer{}, err
	}
	return Peer{
		AddressPort: netip.AddrPortFrom(id.Addr, v.Port),
		Nonce:       id.Nonce,
		Name:        v.Name,
		Version:     ver,
		State:       v.State,
		Score:       v.Score,
		LastSeen:    v.LastSeen,
	}, nil
}

// address returns the address record. It returns leveldb.ErrNotFound if the address is unknown.
func (s *storage) address(ap netip.AddrPort) (Address, error) {
	v, err := s.db.Get(addressKey(ap), nil)
	if err != nil {
		return Address{}, err
	}
	return decodeAddress(ap, v)
}

func (s *storage) hasAddress(ap netip.AddrPort) (bool, error) {
	return s.db.Has(addressKey(ap), nil)
}

func (s *storage) putAddress(a Address) error {
	if !a.AddressPort.Addr().Is4() {
		return errors.New("invalid IP address length")
	}
	v := addressValue{
		Version:     a.Version.String(),
		State:       a.State,
		NextAttempt: a.NextAttempt,
		LastSeen:    a.LastSeen,
	}
	b, err := cbor.Marshal(v)
	if err != nil {
		return err
	}
	return s.db.Put(addressKey(a.AddressPort), b, nil)
}

func (s *storage) addresses() ([]Address, error) {
	sn, err := s.db.GetSnapshot()
	if err != nil {
		return nil, fmt.Errorf("failed to collect addresses: %w", err)
	}
	defer sn.Release()
	it := sn.NewIterator(util.BytesPrefix([]byte{addressPrefix}), nil)
	defer it.Release()
	r := make([]Address, 0)
	for it.Next() {
		ap, kErr := addressFromKey(it.Key())
		if kErr != nil {
			return nil, fmt.Errorf("failed to collect addresses: %w", kErr)
		}
		a, dErr := decodeAddress(ap, it.Value())
		if dErr != nil {
			return nil, fmt.Errorf("failed to collect addresses: %w", dErr)
		}
		r = append(r, a)
	}
	if err = it.Error(); err != nil {
		return nil, fmt.Errorf("failed to collect addresses: %w", err)
	}
	return r, nil
}

func (s *storage) deleteAddresses(addresses []netip.AddrPort) error {
	batch := new(leveldb.Batch)
	for _, ap := range addresses {
		batch.Delete(addressKey(ap))
	}
	return s.db.Write(batch, nil)
}

// peer returns the peer record. It returns leveldb.ErrNotFound if the peer is unknown.
func (s *storage) peer(id peerid.ID) (Peer, error) {
	v, err := s.db.Get(peerKey(id), nil)
	if err != nil {
		return Peer{}, err
	}
	return decodePeer(id, v)
}

func (s *storage) putPeer(peer Peer) error {
	if !peer.AddressPort.Addr().Is4() {
		return errors.New("invalid IP address length")
	}
	if !utf8.ValidString(peer.Name) {
		return errors.New("invalid peer name")
	}
	v := peerValue{
		Port:     peer.AddressPort.Port(),
		Name:     peer.Name,
		Version:  peer.Version.String(),
		State:    peer.State,
		Score:    peer.Score,
		LastSeen: peer.LastSeen,
	}
	b, err := cbor.Marshal(v)
	if err != nil {
		return err
	}
	return s.db.Put(peerKey(peer.ID()), b, nil)
}

// peers returns all peers ordered by ID, so the peers on the same address go together.
func (s *storage) peers() ([]Peer, error) {
	return s.peersByPrefix([]byte{peerPrefix})
}

// peersOnAddr returns all peers on the given address.
func (s *storage) peersOnAddr(addr netip.Addr) ([]Peer, error) {
	return s.peersByPrefix(append([]byte{peerPrefix}, peerid.AddrPrefix(addr)...))
}

func (s *storage) peersByPrefix(prefix []byte) ([]Peer, error) {
	sn, err := s.db.GetSnapshot()
	if err != nil {
		return nil, fmt.Errorf("failed to collect peers: %w", err)
	}
	defer sn.Release()
	it := sn.NewIterator(util.BytesPrefix(prefix), nil)
	defer it.Release()
	r := make([]Peer, 0)
	for it.Next() {
		id, kErr := peerFromKey(it.Key())
		if kErr != nil {
			return nil, fmt.Errorf("failed to collect peers: %w", kErr)
		}
		p, dErr := decodePeer(id, it.Value())
		if dErr != nil {
			return nil, fmt.Errorf("failed to collect peers: %w", dErr)
		}
		r = append(r, p)
	}
	if err = it.Error(); err != nil {
		return nil, fmt.Errorf("failed to collect peers: %w", err)
	}
	return r, nil
}

func (s *storage) deletePeers(ids []peerid.ID) error {
	batch := new(leveldb.Batch)
	for _, id := range ids {
		batch.Delete(peerKey(id))
	}
	return s.db.Write(batch, nil)
}
