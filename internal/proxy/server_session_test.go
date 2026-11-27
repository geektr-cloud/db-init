package proxy

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"
)

// fakeUpstream is a minimal PostgreSQL upstream shared by connection-level
// proxy tests. One listener accepts both the authenticated session connection
// and the later CancelRequest connection, because cancel targets are derived
// from the hijacked connection's remote address.
type fakeUpstream struct {
	addr     string
	listener net.Listener
	params   chan map[string]string
	cancels  chan []byte
	connDone chan struct{}

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup
}

func startFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake upstream: %v", err)
	}
	upstream := &fakeUpstream{
		addr:     listener.Addr().String(),
		listener: listener,
		params:   make(chan map[string]string, 4),
		cancels:  make(chan []byte, 4),
		connDone: make(chan struct{}, 16),
		conns:    make(map[net.Conn]struct{}),
	}
	upstream.wg.Add(1)
	go upstream.accept()
	t.Cleanup(func() {
		_ = listener.Close()
		upstream.mu.Lock()
		for conn := range upstream.conns {
			_ = conn.Close()
		}
		upstream.mu.Unlock()
		upstream.wg.Wait()
	})
	return upstream
}

func (u *fakeUpstream) Addr() string { return u.addr }

func (u *fakeUpstream) accept() {
	defer u.wg.Done()
	for {
		conn, err := u.listener.Accept()
		if err != nil {
			return
		}
		u.mu.Lock()
		u.conns[conn] = struct{}{}
		u.mu.Unlock()
		u.wg.Add(1)
		go u.handle(conn)
	}
}

func (u *fakeUpstream) handle(conn net.Conn) {
	defer u.wg.Done()
	defer func() {
		_ = conn.Close()
		u.mu.Lock()
		delete(u.conns, conn)
		u.mu.Unlock()
		u.connDone <- struct{}{}
	}()

	packet, err := readStartupPacket(conn, maxStartupPacket)
	if err != nil {
		return
	}
	if binary.BigEndian.Uint32(packet[4:8]) == cancelRequestCode {
		u.cancels <- packet
		return
	}
	params, err := parseStartupParams(packet[8:])
	if err != nil {
		return
	}
	u.params <- params

	if err := writeAuthOK(conn); err != nil {
		return
	}
	if err := writeParameterStatuses(conn, map[string]string{
		"server_version":  "17.0",
		"client_encoding": "UTF8",
	}); err != nil {
		return
	}
	if err := writeBackendKeyData(conn, 4242, []byte{1, 2, 3, 4}); err != nil {
		return
	}
	if err := writeReadyForQuery(conn, 'T'); err != nil {
		return
	}

	buffer := make([]byte, 4)
	for {
		if _, err := io.ReadFull(conn, buffer); err != nil {
			return
		}
		if _, err := conn.Write(buffer); err != nil {
			return
		}
	}
}

func (u *fakeUpstream) waitParams(t *testing.T) map[string]string {
	t.Helper()
	select {
	case params := <-u.params:
		return params
	case <-time.After(5 * time.Second):
		t.Fatal("fake upstream did not receive a startup message")
		return nil
	}
}

func (u *fakeUpstream) waitCancel(t *testing.T) []byte {
	t.Helper()
	select {
	case packet := <-u.cancels:
		return packet
	case <-time.After(5 * time.Second):
		t.Fatal("fake upstream did not receive a cancel request")
		return nil
	}
}

// waitConnClosed waits for want upstream connections to finish their handler.
// It proves that proxy shutdown and client disconnects close upstream sockets.
func (u *fakeUpstream) waitConnClosed(t *testing.T, want int) {
	t.Helper()
	for i := 0; i < want; i++ {
		select {
		case <-u.connDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("fake upstream connection %d did not close", i+1)
		}
	}
}

// testProxy runs a Server through the same NewServer, Listen, and Serve calls
// the production command uses, on real loopback listeners.
type testProxy struct {
	server    *Server
	dataAddr  string
	serveDone chan error
}

func startTestProxy(t *testing.T, upstreamAddr string) *testProxy {
	t.Helper()
	server, err := NewServer(ServerConfig{
		Upstream:  "postgres://admin:upstream-secret@" + upstreamAddr + "/postgres?sslmode=disable",
		Database:  "target-db",
		RW:        &Endpoint{Addr: "127.0.0.1:0", User: "generated-user", Password: "generated-secret"},
		ProbeAddr: "127.0.0.1:0",
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := server.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addrs := server.DataAddrs()
	if len(addrs) != 1 {
		server.Close()
		t.Fatalf("data addresses = %v, want one", addrs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	proxy := &testProxy{
		server:    server,
		dataAddr:  addrs[0],
		serveDone: make(chan error, 1),
	}
	go func() { proxy.serveDone <- server.Serve(ctx) }()

	t.Cleanup(func() {
		cancel()
		server.Close()
		select {
		case err := <-proxy.serveDone:
			if err != nil {
				t.Errorf("Serve returned %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not stop")
		}
		server.mu.Lock()
		tracked := len(server.conns)
		server.mu.Unlock()
		if tracked != 0 {
			t.Errorf("%d proxy connections still tracked after shutdown", tracked)
		}
	})
	proxy.waitServing(t)
	return proxy
}

// waitServing waits until Serve has entered its accept phase, removing a
// scheduling race between cleanup and the Serve goroutine.
func (p *testProxy) waitServing(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.server.mu.Lock()
		serving := p.server.serving
		p.server.mu.Unlock()
		if serving {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start serving")
		}
		time.Sleep(time.Millisecond)
	}
}

func dialProxy(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return conn
}

type handshakeResult struct {
	statusKeys  []string
	backendKey  wireMessage
	readyStatus byte
}

func readGatewayHandshake(t *testing.T, conn net.Conn) handshakeResult {
	t.Helper()
	auth := readWireMessage(t, conn)
	if auth.kind != 'R' || len(auth.payload) != 4 || binary.BigEndian.Uint32(auth.payload) != 0 {
		t.Fatalf("authentication message = %+v", auth)
	}

	var result handshakeResult
	for {
		message := readWireMessage(t, conn)
		switch message.kind {
		case 'S':
			key, _, ok := bytes.Cut(message.payload, []byte{0})
			if !ok {
				t.Fatalf("malformed parameter status: %q", message.payload)
			}
			result.statusKeys = append(result.statusKeys, string(key))
		case 'K':
			if len(message.payload) != 8 {
				t.Fatalf("backend key data = %+v", message)
			}
			result.backendKey = message
		case 'Z':
			if len(message.payload) != 1 {
				t.Fatalf("ready for query = %+v", message)
			}
			if result.backendKey.kind == 0 {
				t.Fatal("ready for query arrived before backend key data")
			}
			result.readyStatus = message.payload[0]
			return result
		default:
			t.Fatalf("unexpected handshake message %c", message.kind)
		}
	}
}

func TestServerServeFullHandshakeAndRelay(t *testing.T) {
	upstream := startFakeUpstream(t)
	proxy := startTestProxy(t, upstream.Addr())

	client := dialProxy(t, proxy.dataAddr)
	defer client.Close()

	if _, err := client.Write(startupMessage(map[string]string{
		"user":             "client-user",
		"database":         "client-db",
		"application_name": "client-app",
	})); err != nil {
		t.Fatalf("write client startup: %v", err)
	}

	handshake := readGatewayHandshake(t, client)
	if !reflect.DeepEqual(handshake.statusKeys, []string{"client_encoding", "server_version"}) {
		t.Fatalf("parameter status order = %v", handshake.statusKeys)
	}
	pid := binary.BigEndian.Uint32(handshake.backendKey.payload[0:4])
	secret := handshake.backendKey.payload[4:8]
	if pid != 4242 || !bytes.Equal(secret, []byte{1, 2, 3, 4}) {
		t.Fatalf("backend key data = pid:%d secret:%v", pid, secret)
	}
	if handshake.readyStatus != 'T' {
		t.Fatalf("ready status = %q, want upstream status T", handshake.readyStatus)
	}

	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatalf("write relay data: %v", err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(client, echo); err != nil {
		t.Fatalf("read relay echo: %v", err)
	}
	if string(echo) != "ping" {
		t.Fatalf("relay echo = %q", echo)
	}

	params := upstream.waitParams(t)
	if params["user"] != "generated-user" || params["database"] != "target-db" {
		t.Fatalf("upstream identity params = %v", params)
	}
	if params["application_name"] != "client-app" {
		t.Fatalf("runtime params = %v, want client application_name", params)
	}

	_ = client.Close()
	upstream.waitConnClosed(t, 1)
}

func TestServerServeCancelRequestReachesUpstream(t *testing.T) {
	upstream := startFakeUpstream(t)
	proxy := startTestProxy(t, upstream.Addr())

	client := dialProxy(t, proxy.dataAddr)
	defer client.Close()
	if _, err := client.Write(startupMessage(map[string]string{
		"user":     "client-user",
		"database": "client-db",
	})); err != nil {
		t.Fatalf("write client startup: %v", err)
	}
	handshake := readGatewayHandshake(t, client)
	pid := binary.BigEndian.Uint32(handshake.backendKey.payload[0:4])
	secret := append([]byte(nil), handshake.backendKey.payload[4:8]...)

	cancelClient := dialProxy(t, proxy.dataAddr)
	defer cancelClient.Close()
	packet := make([]byte, 16)
	binary.BigEndian.PutUint32(packet[0:4], 16)
	binary.BigEndian.PutUint32(packet[4:8], cancelRequestCode)
	binary.BigEndian.PutUint32(packet[8:12], pid)
	copy(packet[12:16], secret)
	if _, err := cancelClient.Write(packet); err != nil {
		t.Fatalf("write cancel request: %v", err)
	}

	gotPid, gotSecret := decodeCancelPacket(t, upstream.waitCancel(t))
	if gotPid != pid || !bytes.Equal(gotSecret, secret) {
		t.Fatalf("cancel packet = pid:%d secret:%v, want pid:%d secret:%v", gotPid, gotSecret, pid, secret)
	}

	_ = cancelClient.Close()
	_ = client.Close()
	upstream.waitConnClosed(t, 2)
}
