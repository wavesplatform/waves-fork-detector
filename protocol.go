package main

import (
	"fmt"

	"github.com/wavesplatform/gowaves/pkg/networking"
	"github.com/wavesplatform/gowaves/pkg/proto"
)

// protocol is the implementation of networking.Protocol for Waves network. It is stateless and shared by all
// sessions.
type protocol struct {
	nonce    uint64                       // Nonce of Fork Detector, used to detect connections to itself.
	accepted map[proto.PeerMessageID]bool // Messages that are handled by Fork Detector.
	ping     []byte                       // Serialized keep-alive message.
}

func newProtocol(nonce uint64) (*protocol, error) {
	ping, err := (&proto.GetPeersMessage{}).MarshalBinary()
	if err != nil {
		return nil, fmt.Errorf("failed to create keep-alive message: %w", err)
	}
	// Only the messages marked here as accepted are received, messages of all other types, including unknown
	// ones, are discarded by the session without reading their payload into memory.
	accepted := map[proto.PeerMessageID]bool{
		proto.ContentIDGetPeers:                  true,
		proto.ContentIDPeers:                     true,
		proto.ContentIDGetSignatures:             false,
		proto.ContentIDSignatures:                true,
		proto.ContentIDGetBlock:                  false,
		proto.ContentIDBlock:                     true,
		proto.ContentIDScore:                     true,
		proto.ContentIDTransaction:               false,
		proto.ContentIDInvMicroblock:             true,
		proto.ContentIDMicroblockRequest:         false,
		proto.ContentIDMicroblock:                false,
		proto.ContentIDPBBlock:                   true,
		proto.ContentIDPBMicroBlock:              false,
		proto.ContentIDPBTransaction:             false,
		proto.ContentIDGetBlockIDs:               false,
		proto.ContentIDBlockIDs:                  true,
		proto.ContentIDGetBlockSnapshot:          false,
		proto.ContentIDMicroBlockSnapshot:        false,
		proto.ContentIDBlockSnapshot:             false,
		proto.ContentIDMicroBlockSnapshotRequest: false,
		proto.ContentIDEndorseBlock:              false,
	}
	return &protocol{nonce: nonce, accepted: accepted, ping: ping}, nil
}

func (p *protocol) EmptyHandshake() networking.Handshake {
	return &proto.Handshake{}
}

func (p *protocol) EmptyHeader() networking.Header {
	return &proto.Header{}
}

// Ping returns GetPeers message, every node replies to it with Peers message. So, the keep-alive of the session
// also serves as the periodic request of new addresses.
func (p *protocol) Ping() ([]byte, error) {
	return p.ping, nil
}

// IsAcceptableHandshake rejects only connections to itself. All other checks of the handshake are made by
// the peers registry on registration, because it has to remember the peers that failed them.
func (p *protocol) IsAcceptableHandshake(_ networking.Endpoint, h networking.Handshake) bool {
	hs, ok := h.(*proto.Handshake)
	if !ok {
		return false
	}
	return hs.NodeNonce != p.nonce
}

func (p *protocol) IsAcceptableMessage(_ networking.Endpoint, h networking.Header) bool {
	hdr, ok := h.(*proto.Header)
	if !ok {
		return false
	}
	return p.accepted[hdr.ContentID]
}
