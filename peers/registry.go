package peers

import (
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"sort"
	"sync"
	"time"

	"github.com/syndtr/goleveldb/leveldb"

	"github.com/wavesplatform/gowaves/pkg/logging"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

const (
	delay = 10 * time.Minute
	// activeWindow is the period during which a peer is considered active after it was last seen.
	activeWindow = 96 * time.Hour
	// staleAge is the period after which a peer that was not seen is removed from the storage.
	staleAge = 30 * 24 * time.Hour
)

var (
	// ErrHostile is returned on registration of a hostile peer.
	ErrHostile = errors.New("peer is hostile")
	// ErrAlreadyConnected is returned on registration of the second connection of the same peer.
	ErrAlreadyConnected = errors.New("peer is already connected")
)

// registration is a registered connection of a peer.
type registration struct {
	conn Connection
	// declared is the address the peer listens on: the IP address of the peer with the port from its declared
	// address. It is invalid if the peer declared no address.
	declared netip.AddrPort
}

// Registry keeps track of known addresses, peers and their connections.
//
// A peer is identified by its ID: the IP address and the nonce from its handshake. So, many nodes on the same
// IP address are different peers. An address is a place to connect to, nothing is known about the node behind
// it before the handshake, so addresses are kept separately from peers.
type Registry struct {
	scheme   proto.Scheme
	versions versions
	declared netip.Addr
	storage  *storage

	mu          sync.Mutex
	connections map[peerid.ID]registration
	pending     map[netip.AddrPort]struct{}
	seeds       map[netip.AddrPort]struct{}

	logger *slog.Logger
}

func NewRegistry(
	scheme proto.Scheme, declared proto.TCPAddr, versions []proto.Version, path string, logger *slog.Logger,
) (*Registry, error) {
	s, err := newStorage(path)
	if err != nil {
		return nil, fmt.Errorf("failed to create peers registry: %w", err)
	}
	ap := netip.AddrPort{}
	if !declared.Empty() {
		ap, err = netip.ParseAddrPort(declared.String())
		if err != nil {
			return nil, errors.Join(fmt.Errorf("failed to parse declared address: %w", err), s.close())
		}
	}
	return &Registry{
		scheme:      scheme,
		declared:    ap.Addr(),
		versions:    newVersions(versions),
		storage:     s,
		connections: make(map[peerid.ID]registration),
		pending:     make(map[netip.AddrPort]struct{}),
		seeds:       make(map[netip.AddrPort]struct{}),
		logger:      logger,
	}, nil
}

func (r *Registry) Close() error {
	return r.storage.close()
}

// RegisterPeer registers the peer on the other side of the established connection and returns its ID.
// On any error the peer is not registered, and the caller is supposed to close the connection.
// ErrHostile is returned if the peer is hostile or became hostile because of its handshake, and
// ErrAlreadyConnected if the same peer is already connected by another connection.
func (r *Registry) RegisterPeer(conn Connection) (peerid.ID, error) {
	remote := conn.RemoteAddrPort()
	addr := remote.Addr()
	handshake := conn.Handshake()
	id := peerid.New(addr, handshake.NodeNonce)

	r.mu.Lock()
	defer r.mu.Unlock()

	if conn.Outgoing() {
		delete(r.pending, remote) // The attempt to connect to the address is over.
	}
	if !addr.Is4() {
		return id, fmt.Errorf("failed to register peer: not an IPv4 address: '%s'", addr.String())
	}
	if addr.Compare(r.declared) == 0 {
		return id, errors.New("failed to register peer: connection to itself")
	}

	p, err := r.storage.peer(id)
	if err != nil {
		if !errors.Is(err, leveldb.ErrNotFound) {
			return id, fmt.Errorf("failed to register peer: %w", err)
		}
		p = Peer{AddressPort: netip.AddrPortFrom(addr, 0), Nonce: id.Nonce}
	}
	if p.State == PeerHostile {
		return id, fmt.Errorf("failed to register peer '%s': %w", id.String(), ErrHostile)
	}
	now := time.Now().Round(time.Second)
	if reason := r.hostileReason(conn, handshake); reason != "" {
		if hErr := r.markHostile(p, conn, handshake, now); hErr != nil {
			return id, fmt.Errorf("failed to register peer: %w", hErr)
		}
		return id, fmt.Errorf("failed to register peer '%s': %w: %s", id.String(), ErrHostile, reason)
	}
	if _, ok := r.connections[id]; ok {
		return id, fmt.Errorf("failed to register peer '%s': %w", id.String(), ErrAlreadyConnected)
	}
	port, err := r.declaredPort(addr, handshake)
	if err != nil {
		return id, err
	}
	p.AddressPort = netip.AddrPortFrom(addr, port)
	p.Name = handshake.NodeName
	p.Version = handshake.Version
	p.State = PeerConnected
	p.LastSeen = now
	if putErr := r.storage.putPeer(p); putErr != nil {
		return id, fmt.Errorf("failed to register peer: %w", putErr)
	}
	reg := registration{conn: conn}
	if port != 0 {
		reg.declared = p.AddressPort
	}
	if aErr := r.updateAddressesOnConnect(reg, handshake.Version, now); aErr != nil {
		return id, fmt.Errorf("failed to register peer: %w", aErr)
	}
	if dErr := r.dropReplacedPeers(p); dErr != nil {
		return id, fmt.Errorf("failed to register peer: %w", dErr)
	}
	r.connections[id] = reg
	return id, nil
}

// hostileReason checks the handshake of the peer and returns the reason to consider the peer hostile, or
// an empty string if the peer is acceptable.
func (r *Registry) hostileReason(conn Connection, handshake proto.Handshake) string {
	// The scheme is the last character of the application name, an empty name belongs to no network.
	if app := handshake.AppName; app == "" || app[len(app)-1] != r.scheme {
		return fmt.Sprintf("application name '%s' of another network", app)
	}
	// The version of the peer is compared with the version Fork Detector used in its own handshake.
	expected := r.versions.matchingVersion(handshake.Version)
	if conn.Outgoing() {
		if a, err := r.storage.address(conn.RemoteAddrPort()); err == nil {
			expected = a.Version
		}
	}
	const unacceptableDifference = 2
	if handshake.Version.CmpMinor(expected) >= unacceptableDifference {
		return fmt.Sprintf("version %s is too far from %s", handshake.Version.String(), expected.String())
	}
	return ""
}

// markHostile remembers the peer as hostile. For an outgoing connection the address is also marked, so
// Fork Detector does not connect to it anymore.
func (r *Registry) markHostile(p Peer, conn Connection, handshake proto.Handshake, now time.Time) error {
	p.State = PeerHostile
	p.LastSeen = now
	p.Version = handshake.Version
	p.Name = fmt.Sprintf("%s(%s)", handshake.NodeName, handshake.AppName)
	if err := r.storage.putPeer(p); err != nil {
		return err
	}
	if !conn.Outgoing() {
		return nil
	}
	a, err := r.storage.address(conn.RemoteAddrPort())
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			return nil
		}
		return err
	}
	a.State = PeerHostile
	a.LastSeen = now
	return r.storage.putAddress(a)
}

// declaredPort returns the port the peer listens on, or zero if it is unknown.
func (r *Registry) declaredPort(addr netip.Addr, handshake proto.Handshake) (uint16, error) {
	if handshake.DeclaredAddr.Empty() {
		return 0, nil
	}
	ha, err := netip.ParseAddrPort(handshake.DeclaredAddr.String())
	if err != nil {
		return 0, fmt.Errorf("failed to register peer: invalid declared address: %w", err)
	}
	if ha.Addr().IsLoopback() {
		return 0, fmt.Errorf("failed to register peer: declared address is loopback: '%s'", ha.String())
	}
	if !ha.Addr().Is4() {
		return 0, fmt.Errorf("failed to register peer: declared address is not IPv4: '%s'", ha.String())
	}
	if ha.Addr().Compare(addr) != 0 {
		r.logger.Warn("Declared address does not match actual remote address", slog.String("declared", ha.String()),
			slog.String("remote", addr.String()))
		return 0, nil
	}
	return ha.Port(), nil
}

// updateAddressesOnConnect updates the addresses of the connected peer: the address the connection was
// established to and the address declared by the peer.
func (r *Registry) updateAddressesOnConnect(reg registration, version proto.Version, now time.Time) error {
	for _, ap := range reg.addresses() {
		a, err := r.storage.address(ap)
		if err != nil {
			if !errors.Is(err, leveldb.ErrNotFound) {
				return err
			}
			a = Address{AddressPort: ap}
		}
		a.Version = version
		a.State = PeerConnected
		a.NextAttempt = now
		a.LastSeen = now
		if putErr := r.storage.putAddress(a); putErr != nil {
			return putErr
		}
	}
	return nil
}

// addresses returns the known addresses of the connected peer.
func (reg registration) addresses() []netip.AddrPort {
	const maxAddresses = 2
	r := make([]netip.AddrPort, 0, maxAddresses)
	if reg.conn != nil && reg.conn.Outgoing() {
		r = append(r, reg.conn.RemoteAddrPort())
	}
	if reg.declared.IsValid() && (len(r) == 0 || r[0] != reg.declared) {
		r = append(r, reg.declared)
	}
	return r
}

// dropReplacedPeers removes the records of the peers replaced by the given one: the peers that listened on
// the same address and port and are not connected now. A node gets a new nonce on every start, so such peers are
// the previous lives of the same node.
func (r *Registry) dropReplacedPeers(p Peer) error {
	if p.AddressPort.Port() == 0 {
		return nil // The peer can't be matched with others without the listening port.
	}
	others, err := r.storage.peersOnAddr(p.AddressPort.Addr())
	if err != nil {
		return err
	}
	replaced := make([]peerid.ID, 0)
	for _, o := range others {
		if o.ID() == p.ID() || o.AddressPort != p.AddressPort || o.State == PeerHostile {
			continue
		}
		if _, ok := r.connections[o.ID()]; ok {
			continue
		}
		replaced = append(replaced, o.ID())
	}
	if len(replaced) == 0 {
		return nil
	}
	return r.storage.deletePeers(replaced)
}

// Registered returns the ID of the peer if the given connection is the registered connection of the peer.
func (r *Registry) Registered(conn Connection) (peerid.ID, bool) {
	id := ConnectionID(conn)
	r.mu.Lock()
	defer r.mu.Unlock()

	reg, ok := r.connections[id]
	return id, ok && reg.conn == conn
}

// ConnectedPeers returns the set of IDs of connected peers.
func (r *Registry) ConnectedPeers() map[peerid.ID]struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()

	ids := make(map[peerid.ID]struct{}, len(r.connections))
	for id := range r.connections {
		ids[id] = struct{}{}
	}
	return ids
}

func (r *Registry) UpdatePeerScore(id peerid.ID, score *big.Int) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	p, err := r.storage.peer(id)
	if err != nil {
		return fmt.Errorf("failed to update peer score: %w", err)
	}
	p.Score = score
	p.LastSeen = time.Now().Round(time.Second)
	return r.storage.putPeer(p)
}

// UnregisterConnection unregisters the peer if the given connection is the registered connection of the peer.
// The connection that failed the registration does not affect the peer.
func (r *Registry) UnregisterConnection(conn Connection) error {
	id := ConnectionID(conn)
	r.mu.Lock()
	defer r.mu.Unlock()

	reg, ok := r.connections[id]
	if !ok || reg.conn != conn {
		return nil
	}
	delete(r.connections, id)
	now := time.Now().Round(time.Second)

	p, err := r.storage.peer(id)
	if err != nil {
		return fmt.Errorf("failed to unregister peer '%s': %w", id.String(), err)
	}
	p.LastSeen = now // The peer was alive until this moment.
	if putErr := r.storage.putPeer(p); putErr != nil {
		return fmt.Errorf("failed to unregister peer '%s': %w", id.String(), putErr)
	}
	for _, ap := range reg.addresses() {
		if dErr := r.delayAddress(ap, now, true); dErr != nil {
			return fmt.Errorf("failed to unregister peer '%s': %w", id.String(), dErr)
		}
	}
	return nil
}

// FailAttempt records the failed attempt to connect to the address, the next attempt is delayed.
func (r *Registry) FailAttempt(ap netip.AddrPort) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.pending, ap)
	if err := r.delayAddress(ap, time.Now().Round(time.Second), false); err != nil {
		return fmt.Errorf("failed to record failed attempt to connect to '%s': %w", ap.String(), err)
	}
	return nil
}

// delayAddress postpones the next attempt to connect to the address. Unknown address is ignored.
func (r *Registry) delayAddress(ap netip.AddrPort, now time.Time, seen bool) error {
	a, err := r.storage.address(ap)
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			return nil
		}
		return err
	}
	a.NextAttempt = now.Add(delay)
	if seen {
		a.LastSeen = now
	}
	return r.storage.putAddress(a)
}

// Connections returns the list of connected peers.
func (r *Registry) Connections() ([]Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	connections := make([]Peer, 0, len(r.connections))
	for id, reg := range r.connections {
		sp, err := r.storage.peer(id)
		if err != nil {
			return nil, fmt.Errorf("failed to get active connections: %w", err)
		}
		sp.p = reg.conn
		sp.logger = r.logger.With(slog.String("peer", id.String()))
		connections = append(connections, sp)
	}
	sort.Sort(ByName(connections))
	return connections, nil
}

// AppendAddresses adds new addresses to the storage filtering out already known addresses.
// Function returns the number of newly added addresses.
func (r *Registry) AppendAddresses(addresses []*net.TCPAddr) int {
	return r.appendAddresses(addresses, false)
}

// AppendSeedAddresses adds configured seeds and exempts them from stale-address pruning for this run.
// Existing state and retry times are preserved. It returns the number of newly added addresses.
func (r *Registry) AppendSeedAddresses(addresses []*net.TCPAddr) int {
	return r.appendAddresses(addresses, true)
}

func (r *Registry) appendAddresses(addresses []*net.TCPAddr, seeds bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	count := 0
	for i := range addresses {
		ap := addresses[i].AddrPort()
		ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
		if !ap.Addr().Is4() {
			r.logger.Debug("Skipping non-IPv4 address", slog.String("address", ap.String()))
			continue
		}
		if ap.Addr().IsLoopback() {
			r.logger.Debug("Skipping loopback address", slog.String("address", ap.String()))
			continue
		}
		if ap.Port() == 0 {
			r.logger.Debug("Skipping address without port", slog.String("address", ap.String()))
			continue
		}
		if ap.Addr().Compare(r.declared) == 0 {
			r.logger.Debug("Skipping self address", slog.String("address", ap.String()))
			continue
		}
		if seeds {
			r.seeds[ap] = struct{}{}
		}
		yes, err := r.storage.hasAddress(ap)
		if err != nil {
			r.logger.Debug("Failed to append addresses", logging.Error(err))
			return count
		}
		if !yes {
			a := Address{
				AddressPort: ap,
				State:       PeerUnknown,
				LastSeen:    time.Now().Round(time.Second),
			}
			if putErr := r.storage.putAddress(a); putErr != nil {
				r.logger.Warn("Failed to append addresses", logging.Error(putErr))
				return count
			}
			count++
		}
	}
	return count
}

// Peer returns the peer by its ID.
func (r *Registry) Peer(id peerid.ID) (Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.storage.peer(id)
}

// PeersOnAddr returns all known peers on the given IP address.
func (r *Registry) PeersOnAddr(addr netip.Addr) ([]Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	peers, err := r.storage.peersOnAddr(addr)
	if err != nil {
		return nil, err
	}
	sort.Sort(ByName(peers))
	return peers, nil
}

// Peers returns all known peers.
func (r *Registry) Peers() ([]Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	peers, err := r.storage.peers()
	if err != nil {
		return nil, err
	}
	sort.Sort(ByName(peers))
	return peers, nil
}

// KnownAddresses returns all known addresses.
func (r *Registry) KnownAddresses() ([]Address, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.storage.addresses()
}

func (r *Registry) FriendlyPeers() ([]Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	peers, err := r.storage.peers()
	if err != nil {
		return nil, err
	}
	friends := make([]Peer, 0)
	for _, p := range peers {
		if p.State == PeerConnected {
			friends = append(friends, p)
		}
	}
	sort.Sort(ByName(friends))
	return friends, nil
}

// ActivePeers returns the peers suitable for advertising to other nodes: successfully connected at least once,
// with known listening port, and either connected right now or seen during the active window.
// Only one peer is returned for every listening address.
func (r *Registry) ActivePeers() ([]Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	peers, err := r.storage.peers()
	if err != nil {
		return nil, fmt.Errorf("failed to get active peers: %w", err)
	}
	threshold := time.Now().Add(-activeWindow)
	active := make([]Peer, 0)
	seen := make(map[netip.AddrPort]struct{})
	for _, p := range peers {
		if p.State != PeerConnected || p.AddressPort.Port() == 0 {
			continue
		}
		if _, ok := seen[p.AddressPort]; ok {
			continue
		}
		if _, ok := r.connections[p.ID()]; ok || p.LastSeen.After(threshold) {
			seen[p.AddressPort] = struct{}{}
			active = append(active, p)
		}
	}
	return active, nil
}

// connectedAddresses returns the set of addresses of connected peers.
func (r *Registry) connectedAddresses() map[netip.AddrPort]struct{} {
	m := make(map[netip.AddrPort]struct{}, len(r.connections))
	for _, reg := range r.connections {
		for _, ap := range reg.addresses() {
			m[ap] = struct{}{}
		}
	}
	return m
}

// PruneStalePeers removes the peers and addresses that were not seen longer than the stale age.
// Connected peers, their addresses, configured seeds and the addresses of pending connections are retained
// regardless of age.
// Records without the last seen time get the current time to start counting from.
// Function returns the number of removed records.
func (r *Registry) PruneStalePeers() (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now().Round(time.Second)
	threshold := now.Add(-staleAge)
	peers, err := r.pruneStalePeers(now, threshold)
	if err != nil {
		return 0, fmt.Errorf("failed to prune stale peers: %w", err)
	}
	addresses, err := r.pruneStaleAddresses(now, threshold)
	if err != nil {
		return 0, fmt.Errorf("failed to prune stale addresses: %w", err)
	}
	return peers + addresses, nil
}

func (r *Registry) pruneStalePeers(now, threshold time.Time) (int, error) {
	peers, err := r.storage.peers()
	if err != nil {
		return 0, err
	}
	stale := make([]peerid.ID, 0)
	for _, p := range peers {
		if p.LastSeen.IsZero() {
			p.LastSeen = now
			if putErr := r.storage.putPeer(p); putErr != nil {
				return 0, putErr
			}
			continue
		}
		if _, ok := r.connections[p.ID()]; ok {
			continue
		}
		if p.LastSeen.Before(threshold) {
			stale = append(stale, p.ID())
		}
	}
	if len(stale) == 0 {
		return 0, nil
	}
	if dErr := r.storage.deletePeers(stale); dErr != nil {
		return 0, dErr
	}
	return len(stale), nil
}

func (r *Registry) pruneStaleAddresses(now, threshold time.Time) (int, error) {
	addresses, err := r.storage.addresses()
	if err != nil {
		return 0, err
	}
	connected := r.connectedAddresses()
	stale := make([]netip.AddrPort, 0)
	for _, a := range addresses {
		if a.LastSeen.IsZero() {
			a.LastSeen = now
			if putErr := r.storage.putAddress(a); putErr != nil {
				return 0, putErr
			}
			continue
		}
		if _, ok := r.seeds[a.AddressPort]; ok {
			continue
		}
		if _, ok := connected[a.AddressPort]; ok {
			continue
		}
		if _, ok := r.pending[a.AddressPort]; ok {
			continue
		}
		if a.LastSeen.Before(threshold) {
			stale = append(stale, a.AddressPort)
		}
	}
	if len(stale) == 0 {
		return 0, nil
	}
	if dErr := r.storage.deleteAddresses(stale); dErr != nil {
		return 0, dErr
	}
	return len(stale), nil
}

// TakeAvailableAddresses returns the list of known non-hostile addresses that are not the addresses of connected
// peers and not in the list of pending connections. Returned addresses become pending.
func (r *Registry) TakeAvailableAddresses() ([]netip.AddrPort, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	available := make([]netip.AddrPort, 0)
	addresses, err := r.storage.addresses()
	if err != nil {
		return available, fmt.Errorf("failed to get available addresses from storage: %w", err)
	}
	r.logger.Debug("Getting available addresses", slog.Int("pending", len(r.pending)),
		slog.Int("connected", len(r.connections)))
	connected := r.connectedAddresses()
	now := time.Now()
	for _, a := range addresses {
		if a.State == PeerHostile {
			continue
		}
		if a.AddressPort.Addr().Compare(r.declared) == 0 {
			continue
		}
		if a.NextAttempt.After(now) {
			continue
		}
		if _, ok := connected[a.AddressPort]; ok {
			continue
		}
		if _, ok := r.pending[a.AddressPort]; ok {
			continue
		}
		available = append(available, a.AddressPort)
		r.pending[a.AddressPort] = struct{}{}
	}
	return available, nil
}

type versions []proto.Version

func newVersions(vs []proto.Version) versions {
	sorted := proto.ByVersion(vs)
	sort.Sort(sort.Reverse(sorted))
	for i, v := range sorted {
		sorted[i] = proto.NewVersion(v.Major(), v.Minor(), 0)
	}
	return versions(sorted)
}

func (vs versions) bestVersion() proto.Version {
	return vs[0]
}

// matchingVersion returns the version with the same major and minor numbers as the given one, or the best version
// if there is no such version.
func (vs versions) matchingVersion(v proto.Version) proto.Version {
	for _, x := range vs {
		if v.Major() == x.Major() && v.Minor() == x.Minor() {
			return x
		}
	}
	return vs.bestVersion()
}

func (vs versions) nextVersion(v proto.Version) proto.Version {
	i := 0
	for ; i < len(vs); i++ {
		x := vs[i]
		if v.Major() == x.Major() && v.Minor() == x.Minor() {
			break
		}
	}
	if i >= len(vs)-1 {
		return vs[0]
	}
	return vs[i+1]
}
