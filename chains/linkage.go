package chains

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net/netip"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/wavesplatform/gowaves/pkg/logging"
	"github.com/wavesplatform/gowaves/pkg/proto"

	"github.com/alexeykiselev/waves-fork-detector/peerid"
)

const (
	longForkThreshold = 5
)

var (
	ErrParentNotFound = fmt.Errorf("parent not found")
	ErrRefNotFound    = fmt.Errorf("reference block not found")
)

type Leasher interface {
	Leash(peer peerid.ID) (proto.BlockID, error)
	MoveLeash(id proto.BlockID, peer peerid.ID) error
}

type HistoryProvider interface {
	Leasher
	LCB(peer peerid.ID) (proto.BlockID, error)
	HasBlock(id proto.BlockID) (bool, error)
	LastIDs(id proto.BlockID, count int) ([]proto.BlockID, error)
	PutBlock(block *proto.Block, peer peerid.ID) error
}

type Linkage struct {
	scheme  proto.Scheme
	genesis proto.BlockID

	mu *sync.RWMutex
	st *storage

	logger *slog.Logger
}

func NewLinkage(path string, scheme proto.Scheme, genesis proto.Block, logger *slog.Logger) (*Linkage, error) {
	st, err := newStorage(path, scheme)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize Linkage: %w", err)
	}
	if iniErr := st.initialize(genesis); iniErr != nil {
		return nil, fmt.Errorf("failed to initialize Linkage: %w", iniErr)
	}
	migrated, err := st.migrateLeashes()
	if err != nil {
		return nil, fmt.Errorf("failed to initialize Linkage: %w", err)
	}
	if migrated > 0 {
		logger.Info("Leashes converted to the new storage format", slog.Int("count", migrated))
	}
	return &Linkage{
		scheme:  scheme,
		genesis: genesis.BlockID(),
		mu:      &sync.RWMutex{},
		st:      st,
		logger:  logger,
	}, nil
}

func (l *Linkage) Close() {
	err := l.st.close()
	if err != nil {
		l.logger.Error("Failed to close Linkage", logging.Error(err))
	}
}

func (l *Linkage) PutBlock(block *proto.Block, peer peerid.ID) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	ok, err := l.st.hasBlock(block.BlockID())
	if err != nil {
		return err
	}
	if ok {
		if ulErr := l.st.updateLeash(peer, block.BlockID()); ulErr != nil {
			return ulErr
		}
		return nil
	}
	hasParent, err := l.st.hasBlock(block.Parent)
	if err != nil {
		return err
	}
	if !hasParent {
		return ErrParentNotFound
	}
	if insErr := l.st.putProtoBlock(block); insErr != nil {
		return insErr
	}
	if ulErr := l.st.updateLeash(peer, block.BlockID()); ulErr != nil {
		return ulErr
	}
	return nil
}

func (l *Linkage) PutMicroBlock(inv *proto.MicroBlockInv, peer peerid.ID) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	ok, err := l.st.hasBlock(inv.TotalBlockID)
	if err != nil {
		return err
	}
	if ok {
		if ulErr := l.st.updateLeash(peer, inv.TotalBlockID); ulErr != nil {
			return ulErr
		}
		return nil
	}
	hasRef, err := l.st.hasBlock(inv.Reference)
	if err != nil {
		return err
	}
	if !hasRef {
		return ErrRefNotFound
	}
	if insErr := l.st.putMicroBlock(inv); insErr != nil {
		return insErr
	}
	if ulErr := l.st.updateLeash(peer, inv.TotalBlockID); ulErr != nil {
		return ulErr
	}
	return nil
}

func (l *Linkage) HasLeash(peer peerid.ID) (bool, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	_, err := l.st.leash(peer)
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Leash return the block ID the peer is leashed to. For an unleashed peer the genesis block ID is returned.
func (l *Linkage) Leash(peer peerid.ID) (proto.BlockID, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	lsh, err := l.st.leash(peer)
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			return l.genesis, nil // Return genesis block ID in case of no leash for the peer.
		}
		return proto.BlockID{}, err
	}
	return lsh, nil
}

// LeashScore returns the score of the peer's leash. For an unleashed peer the score of genesis block is returned.
// Error indicates a general storage failure.
func (l *Linkage) LeashScore(peer peerid.ID) (*proto.Score, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	id, err := l.st.leash(peer)
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			id = l.genesis
		}
	}
	bl, err := l.st.block(id)
	if err != nil {
		return nil, fmt.Errorf("failed to get block by ID '%s': %w", id.String(), err)
	}
	return bl.Score, nil
}

// Heads returns list of all chains heads.
func (l *Linkage) Heads() ([]Head, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.st.heads()
}

// ActiveHeads returns list of heads pointed by peers.
func (l *Linkage) ActiveHeads() ([]Head, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.activeHeads()
}

func (l *Linkage) LastIDs(id proto.BlockID, count int) ([]proto.BlockID, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.st.getAncestors(id, count)
}

func (l *Linkage) HasBlock(id proto.BlockID) (bool, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.hasBlock(id)
}

func (l *Linkage) Block(id proto.BlockID) (Block, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.block(id)
}

func (l *Linkage) MoveLeash(id proto.BlockID, peer peerid.ID) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.st.updateLeash(peer, id)
}

func (l *Linkage) Leashes() ([]Leash, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.st.leashes()
}

func (l *Linkage) LogInitialStats() {
	l.mu.RLock()
	defer l.mu.RUnlock()

	heads, err := l.activeHeads()
	if err != nil {
		l.logger.Error("Failed to log statistics", logging.Error(err))
		return
	}
	l.logger.Info("Heads in storage", slog.Int("count", len(heads)))
	for _, head := range heads {
		b, blErr := l.Block(head.BlockID)
		if blErr != nil {
			l.logger.Error("Failed to get block", logging.Error(blErr))
			return
		}
		l.logger.Info("Head", slog.String("block", head.BlockID.String()), slog.Uint64("height", uint64(b.Height)))
	}
	leashes, err := l.st.leashes()
	if err != nil {
		l.logger.Error("Failed to log statistics", logging.Error(err))
		return
	}
	l.logger.Info("Leashes in storage", slog.Int("count", len(leashes)))
	for _, lsh := range leashes {
		l.logger.Info("Leash", slog.String("peer", lsh.Peer.String()), slog.String("block", lsh.BlockID.String()))
	}
}

func (l *Linkage) Stats() (Stats, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	forks, err := l.forks(LookupPeers{})
	if err != nil {
		return Stats{}, fmt.Errorf("failed to get stats: %w", err)
	}
	r := Stats{Short: 0, Long: 0}
	for _, f := range forks {
		if f.Length > longForkThreshold {
			r.Long++
		} else {
			r.Short++
		}
	}
	return r, nil
}

// LCB returns the last common block with the longest chain. For the unleashed peer the genesis block ID is returned.
func (l *Linkage) LCB(peer peerid.ID) (proto.BlockID, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	head, err := l.st.leash(peer)
	if err != nil {
		if errors.Is(err, leveldb.ErrNotFound) {
			return l.genesis, nil // Return genesis block ID in case of no leash for the peer.
		}
		return proto.BlockID{}, fmt.Errorf("failed to get last common block of '%s': %w", peer.String(), err)
	}
	leashes, err := l.st.leashes()
	if err != nil {
		return proto.BlockID{}, fmt.Errorf("failed to get last common block of '%s': %w", peer.String(), err)
	}
	m := make(map[proto.BlockID][]peerid.ID)
	for _, lsh := range leashes {
		m[lsh.BlockID] = append(m[lsh.BlockID], lsh.Peer)
	}
	score := big.NewInt(0)
	peers := 0
	var longest proto.BlockID
	for k, v := range m {
		b, blErr := l.block(k)
		if blErr != nil {
			return proto.BlockID{}, fmt.Errorf("failed to get last common block of '%s': %w", peer.String(), blErr)
		}
		switch score.Cmp(b.Score) {
		case 0:
			if len(v) > peers {
				score = b.Score
				peers = len(v)
				longest = k
			}
		case -1:
			score = b.Score
			longest = k
			peers = len(v)
		}
	}
	if head == longest { // Peer is on the longest fork.
		return head, nil
	}
	lca, lcaErr := l.st.lca(longest, head)
	if lcaErr != nil {
		return proto.BlockID{}, fmt.Errorf("failed to get last common block of '%s': %w", peer.String(), lcaErr)
	}
	return lca, nil
}

// LookupPeers is the filter of peers. A peer passes the filter if its ID or its address is in the filter.
// So, an address selects all peers on it. The empty filter passes every peer.
type LookupPeers struct {
	IDs   map[peerid.ID]struct{}
	Addrs map[netip.Addr]struct{}
}

// IsEmpty reports whether the filter passes every peer.
func (p LookupPeers) IsEmpty() bool {
	return len(p.IDs) == 0 && len(p.Addrs) == 0
}

// Match reports whether the peer passes the filter.
func (p LookupPeers) Match(peer peerid.ID) bool {
	if p.IsEmpty() {
		return true
	}
	if _, ok := p.IDs[peer]; ok {
		return true
	}
	_, ok := p.Addrs[peer.Addr]
	return ok
}

// LeashedPeers returns the peers on the given address that have leashes.
func (l *Linkage) LeashedPeers(addr netip.Addr) ([]peerid.ID, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	leashes, err := l.st.leashesOnAddr(addr)
	if err != nil {
		return nil, err
	}
	r := make([]peerid.ID, len(leashes))
	for i, lsh := range leashes {
		r[i] = lsh.Peer
	}
	return r, nil
}

// InheritLeash gives a leash to the peer that has no leash yet. The peer takes over the leash of another peer on
// the same address that is not in the set of connected peers. The nonce of a node changes on its restart, so
// the node returns as a new peer, and this way it continues from the block it was leashed to instead of starting
// from the genesis block. If there are many such leashes, the one on the block with the biggest score is taken.
// The function reports whether a leash was inherited.
func (l *Linkage) InheritLeash(peer peerid.ID, connected map[peerid.ID]struct{}) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	leashes, err := l.st.leashesOnAddr(peer.Addr)
	if err != nil {
		return false, fmt.Errorf("failed to inherit leash for '%s': %w", peer.String(), err)
	}
	var (
		best      Leash
		bestScore *big.Int
	)
	for _, lsh := range leashes {
		if lsh.Peer == peer {
			return false, nil // The peer already has a leash.
		}
		if _, ok := connected[lsh.Peer]; ok {
			continue // The leash belongs to another connected peer on the same address.
		}
		b, blErr := l.st.block(lsh.BlockID)
		if blErr != nil {
			return false, fmt.Errorf("failed to inherit leash for '%s': %w", peer.String(), blErr)
		}
		if bestScore == nil || b.Score.Cmp(bestScore) > 0 {
			best, bestScore = lsh, b.Score
		}
	}
	if bestScore == nil {
		return false, nil
	}
	if mvErr := l.st.moveLeash(best.Peer, peer, best.BlockID); mvErr != nil {
		return false, fmt.Errorf("failed to inherit leash for '%s': %w", peer.String(), mvErr)
	}
	return true, nil
}

func (l *Linkage) Forks(peers LookupPeers) ([]Fork, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return l.forks(peers)
}

func (l *Linkage) Fork(peer peerid.ID) (Fork, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	leashes, err := l.st.leashes()
	if err != nil {
		return Fork{}, fmt.Errorf("failed to get fork of '%s': %w", peer.String(), err)
	}
	m := make(map[proto.BlockID][]peerid.ID)
	for _, lsh := range leashes {
		m[lsh.BlockID] = append(m[lsh.BlockID], lsh.Peer)
	}
	score := big.NewInt(0)
	peers := 0
	var longest proto.BlockID
	var fork Fork
	for k, v := range m {
		b, blErr := l.block(k)
		if blErr != nil {
			return Fork{}, fmt.Errorf("failed to get fork of '%s': %w", peer.String(), blErr)
		}
		switch score.Cmp(b.Score) {
		case 0:
			if len(v) > peers {
				score = b.Score
				peers = len(v)
				longest = k
			}
		case -1:
			score = b.Score
			longest = k
			peers = len(v)
		}
		if slices.Contains(v, peer) {
			fork = Fork{
				Longest:         false,
				HeadBlock:       b.ID,
				HeadTimestamp:   time.UnixMilli(b.Timestamp),
				HeadGenerator:   b.Generator,
				HeadHeight:      b.Height,
				Score:           b.Score,
				Peers:           v,
				PeersCount:      len(v),
				LastCommonBlock: b.ID,
				Length:          int(b.Height), // Initially length of the fork is the height of the head block.
			}
		}
	}
	if fork.HeadBlock == longest { // Peer is on the longest fork.
		fork.Longest = true
		fork.Length = 0
		return fork, nil
	}
	lcaID, lcaErr := l.st.lca(longest, fork.HeadBlock)
	if lcaErr != nil {
		return Fork{}, fmt.Errorf("failed to get fork of '%s': %w", peer.String(), lcaErr)
	}
	fork.LastCommonBlock = lcaID // Set last common block ID.
	lcaBlock, blErr := l.st.block(lcaID)
	if blErr != nil {
		return Fork{}, fmt.Errorf("failed to get fork of '%s': %w", peer.String(), blErr)
	}
	fork.Length -= int(lcaBlock.Height) // Update length of the fork.

	return fork, nil
}

// ForkGenerators returns the list of generators with the number of generated blocks for the `count` of ancestor \
// of `blockID` block.
func (l *Linkage) ForkGenerators(blockID proto.BlockID, count int) ([]GeneratorStats, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	m := make(map[proto.WavesAddress]int)
	bs, err := l.st.getBlocks(blockID, count)
	if err != nil {
		return nil, fmt.Errorf("failed to get generators: %w", err)
	}
	for _, b := range bs {
		m[b.Generator]++
	}

	stats := make([]GeneratorStats, 0, len(m))
	for k, v := range m {
		stats = append(stats, GeneratorStats{Generator: k, Blocks: v})
	}
	r := byBlocksCountDesc(stats)
	sort.Sort(r)
	return r, nil
}

func (l *Linkage) activeHeads() ([]Head, error) {
	heads, err := l.st.heads()
	if err != nil {
		return nil, fmt.Errorf("failed to get active leashes: %w", err)
	}
	leashes, err := l.st.leashes()
	if err != nil {
		return nil, fmt.Errorf("failed to get active leashes: %w", err)
	}
	leashed := make(map[proto.BlockID]struct{})
	for _, lsh := range leashes {
		leashed[lsh.BlockID] = struct{}{}
	}
	r := make([]Head, 0, len(heads))
	for _, h := range heads {
		if _, ok := leashed[h.BlockID]; ok {
			r = append(r, h)
		}
	}
	return r, nil
}

func (l *Linkage) hasBlock(id proto.BlockID) (bool, error) {
	return l.st.hasBlock(id)
}

func (l *Linkage) block(id proto.BlockID) (Block, error) {
	b, err := l.st.block(id)
	if err != nil {
		return Block{}, err
	}
	bID, err := proto.NewBlockIDFromBytes(b.ID)
	if err != nil {
		return Block{}, fmt.Errorf("failed to get block: %w", err)
	}
	var pID proto.BlockID
	if len(b.Parent) > 0 {
		pID, err = proto.NewBlockIDFromBytes(b.Parent)
		if err != nil {
			return Block{}, fmt.Errorf("failed to get block: %w", err)
		}
	}
	ga, err := proto.NewAddressFromBytes(b.Generator)
	if err != nil {
		return Block{}, fmt.Errorf("failed to get block: %w", err)
	}
	return Block{
		ID:        bID,
		Parent:    pID,
		Height:    b.Height,
		Generator: ga,
		Score:     b.Score,
		Timestamp: safeTimestamp(b.Timestamp),
	}, nil
}

func safeTimestamp(ts uint64) int64 {
	if ts < math.MaxInt64 {
		return int64(ts)
	}
	panic("timestamp is too large")
}

func (l *Linkage) forks(peers LookupPeers) ([]Fork, error) {
	leashes, err := l.st.leashes()
	if err != nil {
		return nil, fmt.Errorf("failed to get forks: %w", err)
	}
	m := make(map[proto.BlockID][]peerid.ID)
	for _, lsh := range leashes {
		if !peers.Match(lsh.Peer) {
			continue // Skip leash if the peer does not pass the filter.
		}
		m[lsh.BlockID] = append(m[lsh.BlockID], lsh.Peer)
	}
	r := make([]Fork, 0, len(m))
	for k, v := range m {
		b, blErr := l.block(k)
		if blErr != nil {
			return nil, fmt.Errorf("failed to get forks: %w", blErr)
		}
		frk := Fork{
			Longest:         false,
			HeadBlock:       b.ID,
			HeadTimestamp:   time.UnixMilli(b.Timestamp),
			HeadGenerator:   b.Generator,
			HeadHeight:      b.Height,
			Score:           b.Score,
			Peers:           v,
			PeersCount:      len(v),
			LastCommonBlock: b.ID,
			Length:          int(b.Height), // Initially length of the fork is the height of the head block.
		}
		r = append(r, frk)
	}
	if len(r) == 0 {
		return r, nil // No leashes pass the filter.
	}
	sort.Sort(byScoreAndPeersDesc(r))

	longest := r[0]
	r[0].Longest = true

	for i := range r {
		lcaID, lcaErr := l.st.lca(longest.HeadBlock, r[i].HeadBlock)
		if lcaErr != nil {
			return nil, fmt.Errorf("failed to get forks: %w", lcaErr)
		}
		r[i].LastCommonBlock = lcaID // Set last common block ID.
		lcaBlock, blErr := l.st.block(lcaID)
		if blErr != nil {
			return nil, fmt.Errorf("failed to get forks: %w", blErr)
		}
		r[i].Length -= int(lcaBlock.Height) // Update length of the fork.
	}

	return r, nil
}
