package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/wavesplatform/gowaves/pkg/networking"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peers"
)

const (
	defaultApplication = "waves"
	dialTimeout        = 5 * time.Second
)

type ConnectionManager struct {
	network  string
	name     string
	nonce    uint64
	declared proto.TCPAddr
	vp       peers.VersionProvider
	net      *networking.Network
	conf     networking.Config // Base configuration of sessions, the handler is set for every session.
	events   chan<- networkEvent
	logger   *slog.Logger
	ndl      *slog.Logger // Network data logger.
}

// NewConnectionManager creates the manager of connections to peers. Events of the connections are reported
// to the events channel. The sessions log the operation of the network stack to the handler nh, adding their own
// namespace. The network data is logged to ndl.
func NewConnectionManager(
	scheme byte, name string, nonce uint32, declared proto.TCPAddr, vp peers.VersionProvider,
	events chan<- networkEvent, logger *slog.Logger, nh slog.Handler, ndl *slog.Logger,
) (*ConnectionManager, error) {
	p, err := newProtocol(uint64(nonce))
	if err != nil {
		return nil, fmt.Errorf("failed to create connection manager: %w", err)
	}
	return &ConnectionManager{
		network:  fmt.Sprintf("%s%c", defaultApplication, scheme),
		name:     name,
		nonce:    uint64(nonce),
		declared: declared,
		vp:       vp,
		net:      networking.NewNetwork(),
		conf:     networking.NewConfig().WithProtocol(p).WithSlogHandler(nh),
		events:   events,
		logger:   logger,
		ndl:      ndl,
	}, nil
}

// Accept serves the incoming connection. It returns when the connection is over, the error is returned only if
// the connection was not established.
func (m *ConnectionManager) Accept(ctx context.Context, conn net.Conn) error {
	m.logger.Debug("New incoming connection", slog.String("remote", conn.RemoteAddr().String()))

	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("failed to handle incoming connection: %w", err)
	}
	ap = unmap(ap)
	ver, err := m.vp.SuggestVersion(ap.Addr())
	if err != nil {
		_ = conn.Close()
		return err
	}
	return m.serve(ctx, conn, ap, ver, true)
}

// Connect establishes and serves the outgoing connection. It returns when the connection is over, the error is
// returned only if the connection was not established.
func (m *ConnectionManager) Connect(ctx context.Context, addr proto.TCPAddr) error {
	m.logger.Debug("New outgoing connection", slog.String("address", addr.String()))
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return err
	}
	ap = unmap(ap)
	ver, err := m.vp.SuggestVersion(ap.Addr())
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", ap.String())
	if err != nil {
		return err
	}
	return m.serve(ctx, conn, ap, ver, false)
}

func (m *ConnectionManager) serve(
	ctx context.Context, conn net.Conn, remote netip.AddrPort, ver proto.Version, incoming bool,
) error {
	handshake := proto.Handshake{
		AppName:      m.network,
		Version:      ver,
		NodeName:     m.name,
		NodeNonce:    m.nonce,
		DeclaredAddr: proto.HandshakeTCPAddr(m.declared),
		Timestamp:    proto.NewTimestampFromTime(time.Now()),
	}
	c := newConnection(ctx, remote, incoming, handshake, m.events, m.logger, m.ndl)
	conf := m.conf.WithHandler(c).WithSlogAttribute(slog.String("peer", remote.String()))
	s, err := m.net.NewSession(ctx, conn, conf)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("failed to create session: %w", err)
	}
	return c.run(s)
}

// unmap converts IPv4-mapped IPv6 address to IPv4, peers are identified by IPv4 addresses.
func unmap(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}
