package peers

import (
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/syndtr/goleveldb/leveldb"

	"github.com/wavesplatform/gowaves/pkg/proto"
)

// VersionProvider selects the protocol version to put into the handshake of Fork Detector.
type VersionProvider interface {
	// SuggestVersion returns the version for the next attempt to connect to the given address.
	SuggestVersion(ap netip.AddrPort) (proto.Version, error)
	// ReplyVersion returns the version to reply with to the handshake of the given version received over
	// an incoming connection.
	ReplyVersion(remote proto.Version) proto.Version
}

// SuggestVersion returns the best version possible for the node on the given address.
// Nothing is known about the node on a new address, so the acceptable versions are tried one by one, every
// attempt with the next version, until the node accepts the connection.
func (r *Registry) SuggestVersion(ap netip.AddrPort) (proto.Version, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	a, err := r.storage.address(ap)
	if err != nil {
		if !errors.Is(err, leveldb.ErrNotFound) {
			return proto.Version{}, err
		}
		ver := r.versions.bestVersion()
		na := Address{
			AddressPort: ap,
			Version:     ver,
			NextAttempt: time.Now().Add(delay).Round(time.Second),
			State:       PeerUnknown,
			LastSeen:    time.Now().Round(time.Second),
		}
		if putErr := r.storage.putAddress(na); putErr != nil {
			return proto.Version{}, fmt.Errorf("failed to save address: %w", putErr)
		}
		return ver, nil
	}
	// We already tried to connect to this address.
	switch a.State {
	case PeerUnknown:
		a.Version = r.versions.nextVersion(a.Version)
		a.NextAttempt = time.Now().Add(delay).Round(time.Second)
		if err = r.storage.putAddress(a); err != nil {
			return proto.Version{}, err
		}
		return a.Version, nil
	case PeerConnected:
		return a.Version, nil
	case PeerHostile:
		return proto.Version{}, errors.New("address is hostile")
	default:
		return proto.Version{}, errors.New("impossible address state")
	}
}

// ReplyVersion returns the acceptable version with the same major and minor numbers as the remote one, or
// the best acceptable version if there is no such version.
func (r *Registry) ReplyVersion(remote proto.Version) proto.Version {
	return r.versions.matchingVersion(remote)
}
