package peers

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"time"

	"github.com/wavesplatform/gowaves/pkg/crypto"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

// Connection is an established connection to a peer.
type Connection interface {
	// Send queues the message for sending to the peer, it does not block.
	Send(msg proto.Message)
	// Handshake returns the handshake received from the peer.
	Handshake() proto.Handshake
	// RemoteAddrPort returns the address of the peer. For an outgoing connection it is the address
	// the connection was established to.
	RemoteAddrPort() netip.AddrPort
	// Outgoing reports whether the connection was established by Fork Detector.
	Outgoing() bool
	// Close asks to close the connection, it does not block and can be called many times.
	Close()
}

// ConnectionID returns the ID of the peer on the other side of the connection.
func ConnectionID(c Connection) peerid.ID {
	return peerid.New(c.RemoteAddrPort().Addr(), c.Handshake().NodeNonce)
}

type HistoryRequester interface {
	ID() peerid.ID
	RequestBlockIDs(ids []proto.BlockID)
	RequestBlock(id proto.BlockID)
}

// Address is a known network address of a node, the place to establish a connection to.
type Address struct {
	AddressPort netip.AddrPort `json:"address"`
	Version     proto.Version  `json:"version"` // The version to use in the next connection attempt.
	State       State          `json:"state"`
	NextAttempt time.Time      `json:"next_attempt"`
	LastSeen    time.Time      `json:"last_seen"`
}

// Peer is a node that sent its handshake at least once. A peer is identified by its IP address and the nonce
// from the handshake, see ID.
type Peer struct {
	// AddressPort is the IP address of the peer and the port from its declared address. The port is zero if
	// the peer declared no address.
	AddressPort netip.AddrPort `json:"address"`
	Nonce       uint64         `json:"nonce"`
	Name        string         `json:"name"`
	Version     proto.Version  `json:"version"`
	State       State          `json:"state"`
	Score       *big.Int       `json:"score"`
	LastSeen    time.Time      `json:"last_seen"`
	p           Connection
	logger      *slog.Logger
}

// MarshalJSON adds the ID of the peer to its JSON representation.
func (p *Peer) MarshalJSON() ([]byte, error) {
	type plain Peer
	return json.Marshal(struct {
		ID peerid.ID `json:"id"`
		*plain
	}{ID: p.ID(), plain: (*plain)(p)})
}

func (p *Peer) String() string {
	sc := p.Score
	if sc == nil {
		sc = big.NewInt(0)
	}
	return fmt.Sprintf("%s-%d '%s' v%s (%s; %s)", p.AddressPort.String(), p.Nonce, p.Name, p.Version, p.State,
		sc.String())
}

// ID returns the identifier of the peer.
func (p *Peer) ID() peerid.ID {
	return peerid.New(p.AddressPort.Addr(), p.Nonce)
}

func (p *Peer) TCPAddr() *net.TCPAddr {
	ip := p.AddressPort.Addr().As4()
	return &net.TCPAddr{
		IP:   net.IPv4(ip[0], ip[1], ip[2], ip[3]),
		Port: int(p.AddressPort.Port()),
	}
}

// log returns the peer's logger, or a discarding logger if the peer has no active connection.
func (p *Peer) log() *slog.Logger {
	if p.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.logger
}

func (p *Peer) Send(msg proto.Message) {
	if p.p != nil {
		p.log().Debug("Sending message")
		p.p.Send(msg)
	}
}

func (p *Peer) RequestBlockIDs(ids []proto.BlockID) {
	protobufVersion := proto.NewVersion(1, 2, 0)
	if p.p.Handshake().Version.Cmp(protobufVersion) < 0 {
		sigs := make([]crypto.Signature, len(ids))
		for i, id := range ids {
			sigs[i] = id.Signature()
		}
		p.log().Debug("Requesting signatures for signatures range",
			slog.String("first", sigs[0].ShortString()), slog.String("last", sigs[len(sigs)-1].ShortString()))
		p.p.Send(&proto.GetSignaturesMessage{Signatures: sigs})
	} else {
		p.log().Debug("Requesting blocks IDs for IDs range",
			slog.String("first", ids[0].ShortString()), slog.String("last", ids[len(ids)-1].ShortString()))
		p.p.Send(&proto.GetBlockIDsMessage{Blocks: ids})
	}
}

func (p *Peer) RequestBlock(id proto.BlockID) {
	p.p.Send(&proto.GetBlockMessage{BlockID: id})
}
