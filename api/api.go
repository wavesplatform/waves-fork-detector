package api

import (
	"compress/flate"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/wavesplatform/gowaves/pkg/logging"
	"github.com/wavesplatform/gowaves/pkg/proto"
	"golang.org/x/sync/errgroup"

	"github.com/alexeykiselev/waves-fork-detector/chains"
	"github.com/alexeykiselev/waves-fork-detector/peerid"
	"github.com/alexeykiselev/waves-fork-detector/peers"
	"github.com/alexeykiselev/waves-fork-detector/version"
)

const defaultTimeout = 30 * time.Second

var (
	//go:embed swagger
	res embed.FS
)

// Logger is a middleware that logs the start and end of each request, along
// with some useful data about what was requested, what the response status was,
// and how long it took to return.
func Logger(l *slog.Logger) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		fn := func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

			t1 := time.Now()
			defer func() {
				l.Debug("Served",
					slog.String("proto", r.Proto),
					slog.String("path", r.URL.Path),
					slog.String("remote", r.RemoteAddr),
					slog.Duration("lat", time.Since(t1)),
					slog.Int("status", ww.Status()),
					slog.Int("size", ww.BytesWritten()),
					slog.String("reqId", middleware.GetReqID(r.Context())))
			}()

			next.ServeHTTP(ww, r)
		}
		return http.HandlerFunc(fn)
	}
}

type API struct {
	ctx      context.Context
	wait     func() error
	registry *peers.Registry
	linkage  *chains.Linkage
	srv      *http.Server
	logger   *slog.Logger
}

func NewAPI(
	registry *peers.Registry, linkage *chains.Linkage, bind string, logger *slog.Logger,
) (*API, error) {
	if bind == "" {
		return nil, errors.New("empty address to bin")
	}
	swaggerFS, err := fs.Sub(res, "swagger")
	if err != nil {
		return nil, fmt.Errorf("failed to get swagger FS: %w", err)
	}

	a := API{registry: registry, linkage: linkage, logger: logger}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(Logger(logger))
	r.Use(middleware.Recoverer)
	r.Use(middleware.Compress(flate.DefaultCompression))
	const apiRoot = "/api"
	r.Mount(apiRoot, a.routes(apiRoot, swaggerFS))
	a.srv = &http.Server{Addr: bind, Handler: r, ReadHeaderTimeout: defaultTimeout, ReadTimeout: defaultTimeout}
	return &a, nil
}

func (a *API) Run(ctx context.Context) {
	g, gc := errgroup.WithContext(ctx)
	a.ctx = gc
	a.wait = g.Wait

	g.Go(a.runServer)
}

// Wait waits for the API server started by Run to stop and returns its error.
func (a *API) Wait() error {
	return a.wait()
}

func (a *API) Shutdown() {
	if err := a.srv.Shutdown(a.ctx); err != nil && !errors.Is(err, context.Canceled) {
		a.logger.Error("Failed to shutdown API", logging.Error(err))
	}
	if err := a.wait(); err != nil {
		a.logger.Warn("Failed to shutdown API", logging.Error(err))
	}
	a.logger.Info("API shutdown successfully")
}

func (a *API) runServer() error {
	err := a.srv.ListenAndServe()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.logger.Error("Failed to start API", logging.Error(err))
		return err
	}
	return nil
}

func (a *API) routes(rootMountPath string, swaggerFS fs.FS) chi.Router {
	r := chi.NewRouter()
	swaggerUI := http.StripPrefix(rootMountPath, http.FileServer(http.FS(swaggerFS)))
	r.Mount("/", swaggerUI)      // swagger UI weil be served at the rootMountPath + ("/index.html" or "/")
	r.Group(func(r chi.Router) { // API routes
		r.Use(middleware.SetHeader("Content-Type", "application/json"))
		r.Get("/peers/all", a.peers)
		r.Get("/peers/friendly", a.friendly)
		r.Get("/peers/{address}", a.peersOnAddress)
		r.Get("/addresses", a.addresses)
		r.Get("/connections", a.connections)
		r.Get("/heads", a.heads)
		r.Get("/leashes", a.leashes)
		r.Get("/status", a.status)
		r.Get("/forks", a.forks)
		r.Get("/longest", a.longest)
		r.Get("/active-forks", a.activeForks)
		r.Get("/fork/{address}", a.fork)
		r.Get("/fork/{address}/generators/{blocks}", a.forkGenerators)
	})
	return r
}

// status returns status information.
func (a *API) status(w http.ResponseWriter, _ *http.Request) {
	goroutines := runtime.NumGoroutine()
	stats, err := a.linkage.Stats()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	all, err := a.registry.Peers()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	friends, err := a.registry.FriendlyPeers()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	connections, err := a.registry.Connections()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	addresses, err := a.registry.KnownAddresses()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	s := status{
		Version:             version.ForkDetectorVersion(),
		ShortForksCount:     stats.Short,
		LongForksCount:      stats.Long,
		AddressesCount:      len(addresses),
		AllPeersCount:       len(all),
		FriendlyPeersCount:  len(friends),
		ConnectedPeersCount: len(connections),
		GoroutinesCount:     goroutines,
	}
	err = json.NewEncoder(w).Encode(s)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal status to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// peers returns the list of all known peers.
func (a *API) peers(w http.ResponseWriter, _ *http.Request) {
	all, err := a.registry.Peers()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	err = json.NewEncoder(w).Encode(all)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal peers to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// peersOnAddress returns the list of known peers selected by the address parameter: all peers on the IP address
// or the single peer with the given ID.
func (a *API) peersOnAddress(w http.ResponseWriter, r *http.Request) {
	sel, err := parseSelector(chi.URLParam(r, "address"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	found, err := a.registry.PeersOnAddr(sel.addr())
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	selected := make([]peers.Peer, 0, len(found))
	for i := range found {
		if sel.match(found[i].ID()) {
			selected = append(selected, found[i])
		}
	}
	err = json.NewEncoder(w).Encode(selected)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal peers to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// addresses returns the list of all known network addresses of nodes.
func (a *API) addresses(w http.ResponseWriter, _ *http.Request) {
	all, err := a.registry.KnownAddresses()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	err = json.NewEncoder(w).Encode(all)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal addresses to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// friendly returns the list of peers that have been successfully connected at least once.
func (a *API) friendly(w http.ResponseWriter, _ *http.Request) {
	friendly, err := a.registry.FriendlyPeers()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	err = json.NewEncoder(w).Encode(friendly)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal peers to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// connections returns the list of active connections.
func (a *API) connections(w http.ResponseWriter, _ *http.Request) {
	connections, err := a.registry.Connections()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	err = json.NewEncoder(w).Encode(connections)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal connections to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// heads returns the combined info about heads for all connected peers.
func (a *API) heads(w http.ResponseWriter, _ *http.Request) {
	heads, err := a.linkage.ActiveHeads()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	infos := make([]headInfo, len(heads))
	for i, h := range heads {
		b, blErr := a.linkage.Block(h.BlockID)
		if blErr != nil {
			http.Error(w, fmt.Sprintf("Failed to complete request: %v", blErr), http.StatusInternalServerError)
			return
		}
		infos[i] = headInfo{
			Number:    h.ID,
			ID:        h.BlockID.String(),
			Height:    b.Height,
			Score:     b.Score,
			Timestamp: time.UnixMilli(b.Timestamp),
		}
	}
	err = json.NewEncoder(w).Encode(infos)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal heads to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// leashes returns the list of all known leashes grouped by block IDs.
func (a *API) leashes(w http.ResponseWriter, _ *http.Request) {
	leashes, err := a.linkage.Leashes()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	m := make(map[proto.BlockID][]string)
	for _, l := range leashes {
		m[l.BlockID] = append(m[l.BlockID], l.Peer.String())
	}
	r := make([]leashInfo, 0, len(m))
	for k, v := range m {
		b, blErr := a.linkage.Block(k)
		if blErr != nil {
			http.Error(w, fmt.Sprintf("Failed to complete request: %v", blErr), http.StatusInternalServerError)
			return
		}
		li := leashInfo{
			BlockID:    b.ID.String(),
			Height:     b.Height,
			Score:      b.Score,
			Timestamp:  time.UnixMilli(b.Timestamp),
			Generator:  b.Generator,
			PeersCount: len(v),
			Peers:      v,
		}
		r = append(r, li)
	}
	sort.Sort(byScoreAndPeersDesc(r))
	err = json.NewEncoder(w).Encode(r)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal leashes to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

func (a *API) forks(w http.ResponseWriter, r *http.Request) {
	a.serveForks(w, r, false)
}

func (a *API) longest(w http.ResponseWriter, r *http.Request) {
	a.serveForks(w, r, true)
}

func (a *API) serveForks(w http.ResponseWriter, r *http.Request, longestOnly bool) {
	ps, err := getPeers(r)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusBadRequest)
		return
	}
	forks, err := a.linkage.Forks(ps)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	if longestOnly {
		if len(forks) == 0 {
			http.Error(w, "Longest fork not found", http.StatusNotFound)
			return
		}
		// Linkage ranks forks after applying the peer filter.
		err = json.NewEncoder(w).Encode(forks[0])
	} else {
		err = json.NewEncoder(w).Encode(forks)
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal status to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// activeForks returns the combined info about forks of connected peers.
func (a *API) activeForks(w http.ResponseWriter, r *http.Request) {
	rps, err := getPeers(r)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusBadRequest)
		return
	}
	connections, err := a.registry.Connections()
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	ps := chains.LookupPeers{IDs: make(map[peerid.ID]struct{}, len(connections))}
	for i := range connections {
		if id := connections[i].ID(); rps.Match(id) {
			ps.IDs[id] = struct{}{}
		}
	}
	forks := make([]chains.Fork, 0)
	if !ps.IsEmpty() { // The empty filter selects all peers, but here it means no connected peers selected.
		forks, err = a.linkage.Forks(ps)
		if err != nil {
			http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
			return
		}
	}
	err = json.NewEncoder(w).Encode(forks)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal status to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// fork returns the info about the fork of the peer selected by the address parameter.
// For a peer ID the single fork is returned. For an IP address the result is the list of forks of all peers
// on the address, because many nodes can work on the same address.
func (a *API) fork(w http.ResponseWriter, r *http.Request) {
	sel, err := parseSelector(chi.URLParam(r, "address"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	forks, err := a.selectedForks(sel)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	if len(forks) == 0 {
		http.Error(w, fmt.Sprintf("Peer '%s' is unknown", sel.String()), http.StatusNotFound)
		return
	}
	if sel.exact {
		err = json.NewEncoder(w).Encode(forks[0])
	} else {
		err = json.NewEncoder(w).Encode(forks)
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal status to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// forkGenerators returns the list of generators of the fork of the peer selected by the address parameter.
// An IP address is accepted only if all peers on the address are on the same fork.
func (a *API) forkGenerators(w http.ResponseWriter, r *http.Request) {
	sel, err := parseSelector(chi.URLParam(r, "address"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	count := chi.URLParam(r, "blocks")
	c, err := strconv.Atoi(count)
	if err != nil {
		http.Error(w, fmt.Sprintf("Invalid number of blocks '%s'", count), http.StatusBadRequest)
		return
	}
	forks, err := a.selectedForks(sel)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	switch len(forks) {
	case 0:
		http.Error(w, fmt.Sprintf("Peer '%s' is unknown", sel.String()), http.StatusNotFound)
		return
	case 1:
	default:
		http.Error(w, fmt.Sprintf("Peers on address '%s' are on %d different forks, specify the peer ID",
			sel.String(), len(forks)), http.StatusConflict)
		return
	}
	fork := forks[0]
	if c == 0 {
		c = fork.Length
		if fork.Longest {
			c = 1000 // For the longest fork we get only generators of 1000 last blocks.
		}
	}
	generators, err := a.linkage.ForkGenerators(fork.HeadBlock, c)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to complete request: %v", err), http.StatusInternalServerError)
		return
	}
	err = json.NewEncoder(w).Encode(generators)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to marshal to JSON: %v", err), http.StatusInternalServerError)
		return
	}
}

// selectedForks returns the forks of the selected peers that have leashes, every fork only once.
func (a *API) selectedForks(sel selector) ([]chains.Fork, error) {
	leashed, err := a.linkage.LeashedPeers(sel.addr())
	if err != nil {
		return nil, err
	}
	forks := make([]chains.Fork, 0, len(leashed))
	heads := make(map[proto.BlockID]struct{}, len(leashed))
	for _, id := range leashed {
		if !sel.match(id) {
			continue
		}
		fork, fErr := a.linkage.Fork(id)
		if fErr != nil {
			return nil, fErr
		}
		if _, ok := heads[fork.HeadBlock]; ok {
			continue
		}
		heads[fork.HeadBlock] = struct{}{}
		forks = append(forks, fork)
	}
	return forks, nil
}

// selector selects peers in requests: either the single peer by its ID in form of "IP-nonce",
// or all peers on the IP address.
type selector struct {
	id    peerid.ID // Only the address is set if not exact.
	exact bool
}

func parseSelector(s string) (selector, error) {
	if id, err := peerid.Parse(s); err == nil {
		return selector{id: id, exact: true}, nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.Unmap().Is4() {
		return selector{}, fmt.Errorf("invalid peer %q: IPv4 address or peer ID 'IP-nonce' expected", s)
	}
	return selector{id: peerid.New(addr, 0), exact: false}, nil
}

func (s selector) addr() netip.Addr {
	return s.id.Addr
}

func (s selector) match(id peerid.ID) bool {
	if s.exact {
		return id == s.id
	}
	return id.Addr == s.id.Addr
}

func (s selector) String() string {
	if s.exact {
		return s.id.String()
	}
	return s.id.Addr.String()
}

// getPeers parses the filter of peers from the comma-separated list of peer IDs and IP addresses.
func getPeers(r *http.Request) (chains.LookupPeers, error) {
	const peersParam = "peers"
	ss := strings.Split(r.URL.Query().Get(peersParam), ",")
	lp := chains.LookupPeers{
		IDs:   make(map[peerid.ID]struct{}, len(ss)),
		Addrs: make(map[netip.Addr]struct{}, len(ss)),
	}
	for _, s := range ss {
		s = strings.TrimSpace(s)
		if len(s) == 0 {
			continue
		}
		sel, err := parseSelector(s)
		if err != nil {
			return chains.LookupPeers{}, err
		}
		if sel.exact {
			lp.IDs[sel.id] = struct{}{}
		} else {
			lp.Addrs[sel.addr()] = struct{}{}
		}
	}
	return lp, nil
}
