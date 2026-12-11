package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"math/rand/v2"
	"net"
	"net/netip"

	"github.com/wavesplatform/gowaves/pkg/crypto"
	"golang.org/x/sync/errgroup"

	"github.com/wavesplatform/gowaves/pkg/logging"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/chains"
	"github.com/alexeykiselev/waves-fork-detector/loading"
	"github.com/alexeykiselev/waves-fork-detector/peerid"
	"github.com/alexeykiselev/waves-fork-detector/peers"
)

// maxPeersInMessage is the limit of addresses in Peers message, exceeding it gets the sender blacklisted.
const maxPeersInMessage = 1000

type Distributor struct {
	ctx  context.Context
	wait func() error

	scheme   proto.Scheme
	registry *peers.Registry
	linkage  *chains.Linkage
	events   <-chan networkEvent

	idsCh   chan loading.IDsPackage
	blockCh chan loading.BlockPackage

	logger *slog.Logger
}

func NewDistributor(
	scheme proto.Scheme, linkage *chains.Linkage, registry *peers.Registry, events <-chan networkEvent,
	logger *slog.Logger,
) *Distributor {
	idsCh := make(chan loading.IDsPackage)
	blockCh := make(chan loading.BlockPackage)
	return &Distributor{
		scheme:   scheme,
		linkage:  linkage,
		registry: registry,
		events:   events,
		idsCh:    idsCh,
		blockCh:  blockCh,
		logger:   logger,
	}
}

func (d *Distributor) Run(ctx context.Context) {
	g, gc := errgroup.WithContext(ctx)
	d.ctx = gc
	d.wait = g.Wait

	g.Go(d.runLoop)
}

func (d *Distributor) Shutdown() {
	if err := d.wait(); err != nil {
		d.logger.Warn("Failed to shutdown Distributor", logging.Error(err))
	}
	close(d.idsCh)
	close(d.blockCh)
	d.logger.Info("Distributor shutdown successfully")
}

func (d *Distributor) IDsCh() <-chan loading.IDsPackage {
	return d.idsCh
}

func (d *Distributor) BlockCh() <-chan loading.BlockPackage {
	return d.blockCh
}

func (d *Distributor) runLoop() error {
	for {
		select {
		case <-d.ctx.Done():
			d.logger.Debug("Distributor shutdown in progress...")
			return nil
		case event := <-d.events:
			d.handleEvent(event)
		}
	}
}

func (d *Distributor) handleEvent(event networkEvent) {
	switch e := event.(type) {
	case connectedEvent:
		d.handleConnected(e.conn)
	case disconnectedEvent:
		d.handleDisconnected(e.conn, e.err)
	case messageEvent:
		d.handleMessage(e.conn, e.message)
	}
}

func (d *Distributor) handleConnected(conn peers.Connection) {
	id, err := d.registry.RegisterPeer(conn)
	if err != nil {
		d.logger.Warn("Failed to register peer, closing connection", slog.String("peer", id.String()),
			logging.Error(err))
		conn.Close()
		return
	}
	// A restarted node returns with a new nonce, so it is a new peer. Let it continue from the leash of
	// the previous peer on the same address.
	inherited, err := d.linkage.InheritLeash(id, d.registry.ConnectedPeers())
	if err != nil {
		d.logger.Warn("Failed to inherit leash", slog.String("peer", id.String()), logging.Error(err))
		return
	}
	if inherited {
		d.logger.Debug("Peer inherited the leash of a disconnected peer on the same address",
			slog.String("peer", id.String()))
	}
}

func (d *Distributor) handleDisconnected(conn peers.Connection, cause error) {
	id := peers.ConnectionID(conn)
	d.logger.Info("Connection with peer closed", slog.String("peer", id.String()))
	if cause != nil {
		d.logger.Debug("Peer failed with error", slog.String("peer", id.String()), logging.Error(cause))
	}
	if err := d.registry.UnregisterConnection(conn); err != nil {
		d.logger.Warn("Failed to unregister peer", slog.String("peer", id.String()), logging.Error(err))
	}
}

func (d *Distributor) handleMessage(conn peers.Connection, msg proto.Message) {
	id, ok := d.registry.Registered(conn)
	if !ok {
		return // Ignore messages of the connections that failed the registration and are closing.
	}
	switch v := msg.(type) {
	case *proto.GetPeersMessage:
		d.handleGetPeersMessage(conn)
	case *proto.PeersMessage:
		d.handlePeersMessage(v)
	case *proto.SignaturesMessage:
		d.handleSignaturesMessage(id, v.Signatures)
	case *proto.BlockMessage:
		d.handleBlockMessage(id, v)
	case *proto.ScoreMessage:
		d.handleScoreMessage(id, v.Score)
	case *proto.MicroBlockInvMessage:
		d.handleMicroBlockInvMessage(id, v)
	case *proto.PBBlockMessage:
		d.handleProtoBlockMessage(id, v)
	case *proto.BlockIDsMessage:
		d.handleBlockIDsMessage(id, v.Blocks)
	}
}

func (d *Distributor) handleScoreMessage(peer peerid.ID, score []byte) {
	s := big.NewInt(0).SetBytes(score)
	d.logger.Debug("New score received", slog.String("score", s.String()), slog.String("peer", peer.String()))
	if err := d.registry.UpdatePeerScore(peer, s); err != nil {
		d.logger.Debug("Failed to update score of peer", slog.String("peer", peer.String()), logging.Error(err))
	}
}

func (d *Distributor) handleBlockMessage(peer peerid.ID, bm *proto.BlockMessage) {
	b := &proto.Block{}
	if err := b.UnmarshalBinary(bm.BlockBytes, d.scheme); err != nil {
		d.logger.Warn("Failed to unmarshal block from peer", slog.String("peer", peer.String()), logging.Error(err))
		return
	}
	d.handleBlock(b, peer)
}

func (d *Distributor) handleProtoBlockMessage(peer peerid.ID, bm *proto.PBBlockMessage) {
	b := &proto.Block{}
	if err := b.UnmarshalFromProtobuf(bm.PBBlockBytes); err != nil {
		d.logger.Warn("Failed to unmarshal protobuf block from peer", slog.String("peer", peer.String()),
			logging.Error(err))
		return
	}
	d.handleBlock(b, peer)
}

func (d *Distributor) handleBlock(block *proto.Block, peer peerid.ID) {
	d.logger.Info("Block received from peer", slog.String("block", block.BlockID().String()),
		slog.String("peer", peer.String()))
	if err := d.linkage.PutBlock(block, peer); err != nil && !errors.Is(err, chains.ErrParentNotFound) {
		d.logger.Warn("Failed to handle block from peer", slog.String("peer", peer.String()),
			logging.Error(fmt.Errorf("failed to append block: %w", err)))
		return
	}
	d.logger.Debug("Block was appended", slog.String("block", block.BlockID().String()),
		slog.String("peer", peer.String()))
	d.blockCh <- loading.BlockPackage{Peer: peer, Block: block}
}

func (d *Distributor) handlePeersMessage(pm *proto.PeersMessage) {
	d.logger.Debug("Peers received", slog.Int("count", len(pm.Peers)))
	addresses := make([]*net.TCPAddr, 0, len(pm.Peers))
	for _, pi := range pm.Peers {
		ap, err := netip.ParseAddrPort(pi.String())
		if err != nil {
			d.logger.Debug("Failed to parse peer address", logging.Error(err))
			continue
		}
		addresses = append(addresses, net.TCPAddrFromAddrPort(ap))
	}
	cnt := d.registry.AppendAddresses(addresses)
	if cnt > 0 {
		d.logger.Info("New peers added", slog.Int("count", cnt))
	}
}

func (d *Distributor) handleGetPeersMessage(conn peers.Connection) {
	d.logger.Debug("Get peers request received", slog.String("peer", conn.RemoteAddrPort().String()))
	activePeers, err := d.registry.ActivePeers()
	if err != nil {
		d.logger.Warn("Failed to get peers", logging.Error(err))
		return
	}
	infos := make([]proto.PeerInfo, 0, len(activePeers))
	for _, p := range activePeers {
		pi := proto.PeerInfo{
			Addr: p.TCPAddr().IP,
			Port: p.AddressPort.Port(),
		}
		infos = append(infos, pi)
	}
	if len(infos) > maxPeersInMessage {
		swap := func(i, j int) { infos[i], infos[j] = infos[j], infos[i] }
		rand.Shuffle(len(infos), swap) //nolint:gosec // No need for crypto random here.
		infos = infos[:maxPeersInMessage]
	}
	conn.Send(&proto.PeersMessage{Peers: infos})
}

func (d *Distributor) handleSignaturesMessage(peer peerid.ID, signatures []crypto.Signature) {
	ids := make([]proto.BlockID, len(signatures))
	for i, s := range signatures {
		ids[i] = proto.NewBlockIDFromSignature(s)
	}
	d.logger.Debug("Signatures received", slog.String("peer", peer.String()))
	d.idsCh <- loading.IDsPackage{Peer: peer, IDs: ids}
}

func (d *Distributor) handleBlockIDsMessage(peer peerid.ID, ids []proto.BlockID) {
	if len(ids) == 0 {
		d.logger.Warn("Empty IDs list received", slog.String("peer", peer.String()))
		return
	}
	d.logger.Debug("Block IDs received", slog.String("first", ids[0].ShortString()),
		slog.String("last", ids[len(ids)-1].ShortString()), slog.String("peer", peer.String()))
	d.idsCh <- loading.IDsPackage{Peer: peer, IDs: ids}
}

func (d *Distributor) handleMicroBlockInvMessage(peer peerid.ID, msg *proto.MicroBlockInvMessage) {
	inv := &proto.MicroBlockInv{}
	if umErr := inv.UnmarshalBinary(msg.Body); umErr != nil {
		d.logger.Warn("Failed to unmarshal MicroBlockInv message", logging.Error(umErr))
		return
	}
	if putErr := d.linkage.PutMicroBlock(inv, peer); putErr != nil {
		d.logger.Warn("Failed to append micro-block", slog.String("block", inv.TotalBlockID.String()),
			slog.String("peer", peer.String()), logging.Error(putErr))
		return
	}
	d.logger.Info("Micro-block received from peer", slog.String("block", inv.TotalBlockID.String()),
		slog.String("peer", peer.String()))
}
