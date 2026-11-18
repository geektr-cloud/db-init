package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Endpoint describes one proxy data listener and the upstream role it uses.
type Endpoint struct {
	Addr     string
	User     string
	Password string
}

// ServerConfig configures a proxy server. At least one of RW and RO must be
// set. ProbeAddr is bound only after every data listener has bound.
type ServerConfig struct {
	Upstream  string
	Database  string
	RW        *Endpoint
	RO        *Endpoint
	ProbeAddr string
}

type dataListener struct {
	endpoint Endpoint
	listener net.Listener
}

type cancelSession struct {
	key    cancelKey
	target cancelTarget
}

// Server serves authentication-free PostgreSQL protocol endpoints.
type Server struct {
	cfg            ServerConfig
	logger         *slog.Logger
	upstreamConfig *pgx.ConnConfig
	listen         func(network, address string) (net.Listener, error)

	mu        sync.Mutex
	listeners []net.Listener
	data      []dataListener
	probe     net.Listener
	probeAddr string
	conns     map[net.Conn]struct{}
	cancels   map[cancelKey]*cancelSession
	closed    chan struct{}
	closing   bool
	serving   bool
}

// NewServer validates cfg and parses the upstream connection string. The
// upstream credentials parsed from cfg.Upstream are replaced per connection.
func NewServer(cfg ServerConfig, logger *slog.Logger) (*Server, error) {
	if cfg.Upstream == "" {
		return nil, errors.New("upstream connection string is required")
	}
	if cfg.Database == "" {
		return nil, errors.New("database is required")
	}
	if cfg.RW == nil && cfg.RO == nil {
		return nil, errors.New("at least one proxy endpoint is required")
	}
	if cfg.RW != nil {
		if cfg.RW.Addr == "" || cfg.RW.User == "" {
			return nil, errors.New("read-write endpoint address and user are required")
		}
	}
	if cfg.RO != nil {
		if cfg.RO.Addr == "" || cfg.RO.User == "" {
			return nil, errors.New("read-only endpoint address and user are required")
		}
	}
	if cfg.ProbeAddr == "" {
		return nil, errors.New("probe address is required")
	}

	upstreamConfig, err := pgx.ParseConfig(cfg.Upstream)
	if err != nil {
		// Do not echo the connection string: it may contain credentials.
		return nil, errors.New("parse UPSTREAM: invalid connection string")
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Server{
		cfg:            cfg,
		logger:         logger,
		upstreamConfig: upstreamConfig,
		listen:         net.Listen,
		conns:          make(map[net.Conn]struct{}),
		cancels:        make(map[cancelKey]*cancelSession),
		closed:         make(chan struct{}),
	}, nil
}

// Listen binds every enabled data listener and then the readiness probe
// listener. If any bind fails, already bound listeners are closed.
func (s *Server) Listen() error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return errors.New("server is closed")
	}
	if len(s.listeners) != 0 {
		s.mu.Unlock()
		return errors.New("server is already listening")
	}
	s.mu.Unlock()

	var data []dataListener
	var all []net.Listener
	cleanup := func() {
		for _, listener := range all {
			_ = listener.Close()
		}
	}
	addData := func(endpoint Endpoint) error {
		listener, err := s.listen("tcp", endpoint.Addr)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", endpoint.Addr, err)
		}
		all = append(all, listener)
		data = append(data, dataListener{endpoint: endpoint, listener: listener})
		return nil
	}

	if s.cfg.RW != nil {
		if err := addData(*s.cfg.RW); err != nil {
			cleanup()
			return err
		}
	}
	if s.cfg.RO != nil {
		if err := addData(*s.cfg.RO); err != nil {
			cleanup()
			return err
		}
	}

	probe, err := s.listen("tcp", s.cfg.ProbeAddr)
	if err != nil {
		cleanup()
		return fmt.Errorf("listen on probe address %s: %w", s.cfg.ProbeAddr, err)
	}
	all = append(all, probe)

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		cleanup()
		return errors.New("server is closed")
	}
	s.listeners = all
	s.data = data
	s.probe = probe
	s.probeAddr = probe.Addr().String()
	s.mu.Unlock()

	for _, listener := range data {
		s.logger.Info("data listener ready", "address", listener.listener.Addr().String())
	}
	s.logger.Info("readiness listener ready", "address", probe.Addr().String())
	return nil
}

// DataAddrs returns the bound data listener addresses.
func (s *Server) DataAddrs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	addrs := make([]string, 0, len(s.data))
	for _, listener := range s.data {
		addrs = append(addrs, listener.listener.Addr().String())
	}
	return addrs
}

// ProbeAddr returns the bound readiness listener address.
func (s *Server) ProbeAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.probeAddr
}

// Serve accepts connections until ctx is canceled or a listener fails. A
// listener failure is fatal for the server; individual connection failures
// only close that connection.
func (s *Server) Serve(ctx context.Context) error {
	s.mu.Lock()
	if len(s.listeners) == 0 {
		s.mu.Unlock()
		return errors.New("server is not listening")
	}
	if s.serving {
		s.mu.Unlock()
		return errors.New("server is already serving")
	}
	s.serving = true
	data := append([]dataListener(nil), s.data...)
	probe := s.probe
	s.mu.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, len(data)+1)

	for i := range data {
		listener := data[i]
		wg.Add(1)
		go s.acceptLoop(runCtx, &wg, listener.listener, &listener.endpoint, false, errCh)
	}
	if probe != nil {
		wg.Add(1)
		go s.acceptLoop(runCtx, &wg, probe, nil, true, errCh)
	}

	var serveErr error
	select {
	case <-ctx.Done():
	case <-s.closed:
		if ctx.Err() == nil {
			serveErr = errors.New("server closed")
		}
	case serveErr = <-errCh:
	}
	cancel()
	s.closeAll()
	wg.Wait()
	return serveErr
}

func (s *Server) acceptLoop(ctx context.Context, wg *sync.WaitGroup, listener net.Listener, endpoint *Endpoint, probe bool, errCh chan<- error) {
	defer wg.Done()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || isClosedError(err) {
				return
			}
			select {
			case errCh <- fmt.Errorf("accept on %s: %w", listener.Addr(), err):
			default:
			}
			return
		}
		if probe {
			_ = conn.Close()
			continue
		}
		if !s.trackConn(conn) {
			_ = conn.Close()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer s.untrackConn(conn)
			defer conn.Close()
			s.handleConn(ctx, conn, *endpoint)
		}()
	}
}

func (s *Server) handleConn(ctx context.Context, client net.Conn, endpoint Endpoint) {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = client.Close()
		case <-done:
		}
	}()

	_ = client.SetDeadline(time.Now().Add(handshakeTimeout))
	startup, err := readStartup(client)
	if err != nil {
		var protocolErr *protocolError
		if errors.As(err, &protocolErr) {
			_ = writeErrorResponse(client, protocolErr.code, protocolErr.message)
			s.logger.Warn("client startup rejected", "error", err)
		} else {
			s.logger.Debug("client startup failed", "error", err)
		}
		return
	}
	_ = client.SetDeadline(time.Time{})

	if startup.cancelKey != nil {
		s.handleCancel(*startup.cancelKey)
		return
	}

	upstreamConfig := buildUpstreamConfig(s.upstreamConfig, endpoint.User, endpoint.Password, s.cfg.Database, startup.params)
	connectCtx, cancelConnect := context.WithTimeout(ctx, handshakeTimeout)
	upstream, err := pgx.ConnectConfig(connectCtx, upstreamConfig)
	cancelConnect()
	if err != nil {
		if ctx.Err() == nil {
			_ = client.SetWriteDeadline(time.Now().Add(cancelTimeout))
			_ = writeErrorResponse(client, "08006", "could not connect to upstream")
		}
		s.logger.Warn("upstream connection failed", "endpoint", endpoint.Addr, "error", err)
		return
	}

	// SyncConn flushes any bytes pgx may have read into its frontend buffer so
	// the raw connection can be hijacked without losing upstream data.
	pgConn := upstream.PgConn()
	syncCtx, cancelSync := context.WithTimeout(ctx, handshakeTimeout)
	err = pgConn.SyncConn(syncCtx)
	cancelSync()
	if err != nil {
		_ = upstream.Close(context.Background())
		if ctx.Err() == nil {
			_ = client.SetWriteDeadline(time.Now().Add(cancelTimeout))
			_ = writeErrorResponse(client, "08006", "could not synchronize upstream connection")
		}
		s.logger.Warn("upstream sync failed", "endpoint", endpoint.Addr, "error", err)
		return
	}

	hijacked, err := pgConn.Hijack()
	if err != nil {
		_ = upstream.Close(context.Background())
		_ = client.SetWriteDeadline(time.Now().Add(cancelTimeout))
		_ = writeErrorResponse(client, "08006", "could not take over upstream connection")
		s.logger.Warn("upstream hijack failed", "endpoint", endpoint.Addr, "error", err)
		return
	}
	raw := hijacked.Conn
	if raw == nil {
		_ = writeErrorResponse(client, "08006", "upstream connection is unavailable")
		return
	}
	if !s.trackConn(raw) {
		_ = raw.Close()
		return
	}
	defer s.untrackConn(raw)
	defer raw.Close()

	secret := append([]byte(nil), hijacked.SecretKey...)
	clientSecret := secret
	if len(clientSecret) == 0 {
		// Keep the BackendKeyData message well formed. A zero key cannot match
		// any registered session, so such cancel requests are ignored.
		clientSecret = []byte{0, 0, 0, 0}
	}
	if len(secret) > 0 {
		session := &cancelSession{
			key:    cancelKey{pid: hijacked.PID, secret: string(secret)},
			target: newCancelTarget(hijacked),
		}
		s.registerCancel(session)
		defer s.unregisterCancel(session)
	}

	_ = client.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	if err := writeAuthOK(client); err != nil {
		s.logger.Debug("write authentication ok failed", "error", err)
		return
	}
	if err := writeParameterStatuses(client, hijacked.ParameterStatuses); err != nil {
		s.logger.Debug("write parameter statuses failed", "error", err)
		return
	}
	if err := writeBackendKeyData(client, hijacked.PID, clientSecret); err != nil {
		s.logger.Debug("write backend key data failed", "error", err)
		return
	}
	if err := writeReadyForQuery(client, hijacked.TxStatus); err != nil {
		s.logger.Debug("write ready for query failed", "error", err)
		return
	}
	_ = client.SetWriteDeadline(time.Time{})

	relay(client, raw)
}

func (s *Server) handleCancel(key cancelKey) {
	s.mu.Lock()
	session := s.cancels[key]
	s.mu.Unlock()
	if session == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cancelTimeout)
	defer cancel()
	if err := session.target.cancel(ctx); err != nil {
		s.logger.Debug("upstream cancel request failed", "error", err)
	}
}

func relay(client, upstream net.Conn) {
	var once sync.Once
	closeBoth := func() {
		once.Do(func() {
			_ = client.Close()
			_ = upstream.Close()
		})
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, client)
		closeBoth()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		closeBoth()
	}()
	wg.Wait()
}

func (s *Server) trackConn(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.conns[conn] = struct{}{}
	return true
}

func (s *Server) untrackConn(conn net.Conn) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
}

func (s *Server) registerCancel(session *cancelSession) {
	s.mu.Lock()
	if !s.closing {
		s.cancels[session.key] = session
	}
	s.mu.Unlock()
}

func (s *Server) unregisterCancel(session *cancelSession) {
	s.mu.Lock()
	if current, ok := s.cancels[session.key]; ok && current == session {
		delete(s.cancels, session.key)
	}
	s.mu.Unlock()
}

// Close closes all listeners and active connections.
func (s *Server) Close() {
	s.closeAll()
}

func (s *Server) closeAll() {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.closing = true
	close(s.closed)
	listeners := append([]net.Listener(nil), s.listeners...)
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.listeners = nil
	s.data = nil
	s.probe = nil
	s.conns = make(map[net.Conn]struct{})
	s.cancels = make(map[cancelKey]*cancelSession)
	s.mu.Unlock()

	for _, listener := range listeners {
		_ = listener.Close()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
}
