package proxy

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"flag"
	"io"
	"math/big"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestParseConfigDefaults(t *testing.T) {
	env := map[string]string{
		"UPSTREAM": "postgres://admin:secret@db:5432/postgres",
		"DATABASE": "app",
	}
	cfg, err := ParseConfig(nil, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Username != "app" || cfg.ROUsername != "app-ro" {
		t.Fatalf("roles = %q/%q, want app/app-ro", cfg.Username, cfg.ROUsername)
	}
	if !cfg.FwdRW || cfg.FwdRO {
		t.Fatalf("forwarding = rw:%v ro:%v, want rw:true ro:false", cfg.FwdRW, cfg.FwdRO)
	}
	if cfg.Port != 5432 || cfg.ROPort != 6543 || cfg.ProbePort != 7654 {
		t.Fatalf("ports = %d/%d/%d", cfg.Port, cfg.ROPort, cfg.ProbePort)
	}
	if cfg.WaitPeriod != time.Second || cfg.WaitTimeout != 30*time.Second {
		t.Fatalf("waits = %s/%s", cfg.WaitPeriod, cfg.WaitTimeout)
	}
	if cfg.ExpectedVersions != nil || cfg.ExpectedExtensions != nil {
		t.Fatalf("expectations = %v/%v, want nil", cfg.ExpectedVersions, cfg.ExpectedExtensions)
	}
}

func TestParseConfigEnvOverrides(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":             "postgres://admin:secret@db:5432/postgres",
		"DATABASE":             "app",
		"USERNAME":             "rw",
		"RO_USERNAME":          "reader",
		"FWD_RW":               "false",
		"FWD_RO":               "true",
		"PORT":                 "1111",
		"RO_PORT":              "2222",
		"PROBE_PORT":           "3333",
		"WAIT_PERIOD_SECONDS":  "2.5",
		"WAIT_TIMEOUT_SECONDS": "9",
		"EXPECTED_VERSIONS":    "16, 17.1",
		"EXPECTED_EXTENSIONS":  "vector@0.8, pgcrypto",
	}
	cfg, err := ParseConfig(nil, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Username != "rw" || cfg.ROUsername != "reader" {
		t.Fatalf("roles = %q/%q", cfg.Username, cfg.ROUsername)
	}
	if cfg.FwdRW || !cfg.FwdRO {
		t.Fatalf("forwarding = rw:%v ro:%v", cfg.FwdRW, cfg.FwdRO)
	}
	if cfg.Port != 1111 || cfg.ROPort != 2222 || cfg.ProbePort != 3333 {
		t.Fatalf("ports = %d/%d/%d", cfg.Port, cfg.ROPort, cfg.ProbePort)
	}
	if cfg.WaitPeriod != 2500*time.Millisecond || cfg.WaitTimeout != 9*time.Second {
		t.Fatalf("waits = %s/%s", cfg.WaitPeriod, cfg.WaitTimeout)
	}
	if !reflect.DeepEqual(cfg.ExpectedVersions, []string{"16", "17.1"}) {
		t.Fatalf("versions = %v", cfg.ExpectedVersions)
	}
	if !reflect.DeepEqual(cfg.ExpectedExtensions, []string{"vector@0.8", "pgcrypto"}) {
		t.Fatalf("extensions = %v", cfg.ExpectedExtensions)
	}
}

func TestParseConfigFlagsOverrideEnv(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":            "postgres://admin:secret@db:5432/postgres",
		"DATABASE":            "app",
		"USERNAME":            "envuser",
		"PORT":                "1111",
		"EXPECTED_VERSIONS":   "16",
		"EXPECTED_EXTENSIONS": "vector",
	}
	cfg, err := ParseConfig([]string{
		"--username=flagu",
		"--port=1234",
		"--ro-port=2345",
		"--probe-port=3456",
		"--fwd-rw=false",
		"--fwd-ro=true",
		"--wait-period-seconds=3",
		"--wait-timeout-seconds=4",
		"--expected-versions=15,17",
		"--expected-extensions=pgcrypto",
	}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Username != "flagu" || cfg.ROUsername != "flagu-ro" {
		t.Fatalf("roles = %q/%q", cfg.Username, cfg.ROUsername)
	}
	if cfg.Port != 1234 || cfg.ROPort != 2345 || cfg.ProbePort != 3456 {
		t.Fatalf("ports = %d/%d/%d", cfg.Port, cfg.ROPort, cfg.ProbePort)
	}
	if cfg.FwdRW || !cfg.FwdRO {
		t.Fatalf("forwarding = rw:%v ro:%v", cfg.FwdRW, cfg.FwdRO)
	}
	if cfg.WaitPeriod != 3*time.Second || cfg.WaitTimeout != 4*time.Second {
		t.Fatalf("waits = %s/%s", cfg.WaitPeriod, cfg.WaitTimeout)
	}
	if !reflect.DeepEqual(cfg.ExpectedVersions, []string{"15", "17"}) {
		t.Fatalf("versions = %v, want env replaced by flags", cfg.ExpectedVersions)
	}
	if !reflect.DeepEqual(cfg.ExpectedExtensions, []string{"pgcrypto"}) {
		t.Fatalf("extensions = %v", cfg.ExpectedExtensions)
	}
}

func TestParseConfigExplicitROUserWinsOverDerivedName(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":    "postgres://admin:secret@db:5432/postgres",
		"DATABASE":    "app",
		"RO_USERNAME": "reader",
	}
	cfg, err := ParseConfig([]string{"--username=rw"}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Username != "rw" || cfg.ROUsername != "reader" {
		t.Fatalf("roles = %q/%q, want rw/reader", cfg.Username, cfg.ROUsername)
	}
}

func TestParseConfigUsernameDefaultsToFlagDatabase(t *testing.T) {
	env := map[string]string{
		"UPSTREAM": "postgres://admin:secret@db:5432/postgres",
	}
	cfg, err := ParseConfig([]string{"--database=mydb"}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.Database != "mydb" || cfg.Username != "mydb" || cfg.ROUsername != "mydb-ro" {
		t.Fatalf("database/roles = %q/%q/%q", cfg.Database, cfg.Username, cfg.ROUsername)
	}
}

func TestParseConfigRepeatedListFlagsAppend(t *testing.T) {
	env := map[string]string{
		"UPSTREAM": "postgres://admin:secret@db:5432/postgres",
		"DATABASE": "app",
	}
	cfg, err := ParseConfig([]string{
		"--expected-versions=15",
		"--expected-versions=17",
		"--expected-extensions=a",
		"--expected-extensions=b,c",
	}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if !reflect.DeepEqual(cfg.ExpectedVersions, []string{"15", "17"}) {
		t.Fatalf("versions = %v", cfg.ExpectedVersions)
	}
	if !reflect.DeepEqual(cfg.ExpectedExtensions, []string{"a", "b", "c"}) {
		t.Fatalf("extensions = %v", cfg.ExpectedExtensions)
	}
}

func TestParseConfigValidFlagIgnoresInvalidEnv(t *testing.T) {
	env := map[string]string{
		"UPSTREAM":             "postgres://admin:secret@db:5432/postgres",
		"DATABASE":             "app",
		"FWD_RW":               "not-a-bool",
		"PORT":                 "not-a-port",
		"WAIT_TIMEOUT_SECONDS": "not-seconds",
	}
	cfg, err := ParseConfig([]string{
		"--fwd-rw=false",
		"--fwd-ro=true",
		"--port=6000",
		"--wait-timeout-seconds=5",
	}, lookupEnv(env), io.Discard)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.FwdRW || !cfg.FwdRO || cfg.Port != 6000 || cfg.WaitTimeout != 5*time.Second {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestParseConfigErrors(t *testing.T) {
	base := map[string]string{
		"UPSTREAM": "postgres://admin:secret@db:5432/postgres",
		"DATABASE": "app",
	}
	tests := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{name: "missing upstream", env: map[string]string{"DATABASE": "app"}, want: "UPSTREAM"},
		{name: "missing database", env: map[string]string{"UPSTREAM": base["UPSTREAM"]}, want: "DATABASE"},
		{name: "both endpoints disabled", env: base, args: []string{"--fwd-rw=false", "--fwd-ro=false"}, want: "FWD_RW"},
		{name: "invalid env bool", env: mergeEnv(base, "FWD_RO", "maybe"), want: "FWD_RO"},
		{name: "invalid env port", env: mergeEnv(base, "PORT", "99999"), want: "PORT"},
		{name: "invalid env seconds", env: mergeEnv(base, "WAIT_TIMEOUT_SECONDS", "-1"), want: "WAIT_TIMEOUT_SECONDS"},
		{name: "invalid flag port", env: base, args: []string{"--port=70000"}, want: "port"},
		{name: "negative flag seconds", env: base, args: []string{"--wait-period-seconds=-2"}, want: "wait-period-seconds"},
		{name: "unexpected argument", env: base, args: []string{"extra"}, want: "unexpected arguments"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseConfig(test.args, lookupEnv(test.env), io.Discard)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want substring %q", err, test.want)
			}
		})
	}
}

func TestParseConfigHelpDoesNotLeakUpstreamPassword(t *testing.T) {
	env := map[string]string{
		"UPSTREAM": "postgres://admin:sup3r-secret@db:5432/postgres",
		"DATABASE": "app",
	}
	var output bytes.Buffer
	_, err := ParseConfig([]string{"--help"}, lookupEnv(env), &output)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	if strings.Contains(output.String(), "sup3r-secret") {
		t.Fatal("usage output leaked the upstream password")
	}
}

func lookupEnv(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	}
}

func mergeEnv(env map[string]string, key, value string) map[string]string {
	merged := make(map[string]string, len(env)+1)
	for k, v := range env {
		merged[k] = v
	}
	merged[key] = value
	return merged
}

func TestReadStartupRejectsSSLAndGSSThenParsesStartup(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))

	type outcome struct {
		result startupResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := readStartup(server)
		done <- outcome{result: result, err: err}
	}()

	writeAndExpectN(t, client, encryptionRequest(sslRequestCode))
	writeAndExpectN(t, client, encryptionRequest(gssEncRequestCode))
	if _, err := client.Write(startupMessage(map[string]string{
		"user":             "client-user",
		"database":         "client-db",
		"application_name": "proxy-test",
	})); err != nil {
		t.Fatalf("write startup: %v", err)
	}

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("readStartup: %v", got.err)
		}
		if got.result.cancelKey != nil {
			t.Fatal("unexpected cancel request")
		}
		if got.result.params["user"] != "client-user" || got.result.params["database"] != "client-db" || got.result.params["application_name"] != "proxy-test" {
			t.Fatalf("params = %v", got.result.params)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for startup")
	}
}

func TestReadStartupCancelRequest(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))

	done := make(chan startupResult, 1)
	errCh := make(chan error, 1)
	go func() {
		result, err := readStartup(server)
		if err != nil {
			errCh <- err
			return
		}
		done <- result
	}()

	packet := make([]byte, 16)
	binary.BigEndian.PutUint32(packet[0:4], 16)
	binary.BigEndian.PutUint32(packet[4:8], cancelRequestCode)
	binary.BigEndian.PutUint32(packet[8:12], 4242)
	copy(packet[12:16], []byte{1, 2, 3, 4})
	if _, err := client.Write(packet); err != nil {
		t.Fatalf("write cancel: %v", err)
	}

	select {
	case err := <-errCh:
		t.Fatalf("readStartup: %v", err)
	case result := <-done:
		if result.cancelKey == nil {
			t.Fatal("expected cancel key")
		}
		if result.cancelKey.pid != 4242 || result.cancelKey.secret != string([]byte{1, 2, 3, 4}) {
			t.Fatalf("cancel key = %+v", *result.cancelKey)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancel request")
	}
}

func TestReadStartupCancelSecretLengths(t *testing.T) {
	tests := []struct {
		name    string
		secret  []byte
		wantErr bool
	}{
		{name: "minimum", secret: []byte{1, 2, 3, 4}},
		{name: "maximum", secret: bytes.Repeat([]byte{7}, maxCancelSecret)},
		{name: "too short", secret: []byte{1, 2, 3}, wantErr: true},
		{name: "too long", secret: bytes.Repeat([]byte{7}, maxCancelSecret+1), wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			packet := make([]byte, 12+len(test.secret))
			binary.BigEndian.PutUint32(packet[0:4], uint32(len(packet)))
			binary.BigEndian.PutUint32(packet[4:8], cancelRequestCode)
			binary.BigEndian.PutUint32(packet[8:12], 4242)
			copy(packet[12:], test.secret)

			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			_ = client.SetDeadline(time.Now().Add(5 * time.Second))
			_ = server.SetDeadline(time.Now().Add(5 * time.Second))

			go func() { _, _ = client.Write(packet) }()
			result, err := readStartup(server)
			if test.wantErr {
				var protocolErr *protocolError
				if !errors.As(err, &protocolErr) {
					t.Fatalf("err = %v, want protocol error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("readStartup: %v", err)
			}
			if result.cancelKey == nil {
				t.Fatal("expected cancel key")
			}
			if result.cancelKey.pid != 4242 || result.cancelKey.secret != string(test.secret) {
				t.Fatalf("cancel key = %+v", *result.cancelKey)
			}
		})
	}
}

func TestCancelTargetPlaintext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	packets := make(chan []byte, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		packet, err := readCancelPacketFromConn(conn)
		if err == nil {
			packets <- packet
		}
	}()

	target := cancelTarget{
		network: "tcp",
		address: listener.Addr().String(),
		pid:     4242,
		secret:  []byte("plaintext-secret"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := target.cancel(ctx); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	packet := receiveCancelPacket(t, packets)
	pid, secret := decodeCancelPacket(t, packet)
	if pid != 4242 || !bytes.Equal(secret, []byte("plaintext-secret")) {
		t.Fatalf("cancel packet = pid:%d secret:%v", pid, secret)
	}
}

func TestCancelTargetTLS(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "sslrequest"
		if direct {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			certificate, clientConfig := testTLSCertificate(t)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			defer listener.Close()

			packets := make(chan []byte, 1)
			serverConfig := &tls.Config{Certificates: []tls.Certificate{certificate}}
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				tlsConn := tls.Server(conn, serverConfig)
				if !direct {
					var request [8]byte
					if _, err := io.ReadFull(conn, request[:]); err != nil {
						return
					}
					if binary.BigEndian.Uint32(request[0:4]) != 8 || binary.BigEndian.Uint32(request[4:8]) != sslRequestCode {
						return
					}
					if _, err := conn.Write([]byte{'S'}); err != nil {
						return
					}
				}
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				packet, err := readCancelPacketFromConn(tlsConn)
				if err == nil {
					packets <- packet
				}
			}()

			sslNegotiation := ""
			if direct {
				sslNegotiation = "direct"
			}
			target := cancelTarget{
				network:        "tcp",
				address:        listener.Addr().String(),
				pid:            5151,
				secret:         []byte("tls-secret"),
				tlsConfig:      clientConfig,
				sslNegotiation: sslNegotiation,
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := target.cancel(ctx); err != nil {
				t.Fatalf("cancel: %v", err)
			}

			packet := receiveCancelPacket(t, packets)
			pid, secret := decodeCancelPacket(t, packet)
			if pid != 5151 || !bytes.Equal(secret, []byte("tls-secret")) {
				t.Fatalf("cancel packet = pid:%d secret:%v", pid, secret)
			}
		})
	}
}

func TestReadStartupRejectsOversizedPacket(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	var header [4]byte
	binary.BigEndian.PutUint32(header[:], maxStartupPacket+1)
	go func() {
		_, _ = client.Write(header[:])
	}()

	_, err := readStartupPacket(server, maxStartupPacket)
	var protocolErr *protocolError
	if !errors.As(err, &protocolErr) || protocolErr.code != "08P01" {
		t.Fatalf("err = %v, want protocol error", err)
	}
}

func TestReadStartupRejectsWrongProtocol(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	go func() {
		_, _ = client.Write(startupMessageWithVersion(2<<16, nil))
	}()

	_, err := readStartup(server)
	var protocolErr *protocolError
	if !errors.As(err, &protocolErr) || protocolErr.code != "0A000" {
		t.Fatalf("err = %v, want unsupported protocol error", err)
	}
}

func TestWriteBackendMessages(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeAuthOK(&buffer); err != nil {
		t.Fatalf("writeAuthOK: %v", err)
	}
	if err := writeParameterStatuses(&buffer, map[string]string{
		"server_version":              "17.2",
		"client_encoding":             "UTF8",
		"standard_conforming_strings": "on",
	}); err != nil {
		t.Fatalf("writeParameterStatuses: %v", err)
	}
	if err := writeBackendKeyData(&buffer, 1234, []byte{9, 8, 7, 6}); err != nil {
		t.Fatalf("writeBackendKeyData: %v", err)
	}
	if err := writeReadyForQuery(&buffer, 'I'); err != nil {
		t.Fatalf("writeReadyForQuery: %v", err)
	}

	messages := decodeMessages(t, buffer.Bytes())
	if len(messages) != 6 {
		t.Fatalf("got %d messages", len(messages))
	}
	if messages[0].kind != 'R' || len(messages[0].payload) != 4 || binary.BigEndian.Uint32(messages[0].payload) != 0 {
		t.Fatalf("authentication message = %+v", messages[0])
	}

	wantKeys := []string{"client_encoding", "server_version", "standard_conforming_strings"}
	for i, want := range wantKeys {
		message := messages[1+i]
		if message.kind != 'S' {
			t.Fatalf("message %d kind = %c, want S", 1+i, message.kind)
		}
		key, value, ok := strings.Cut(string(message.payload), "\x00")
		if !ok || key != want || !strings.HasSuffix(string(message.payload), "\x00") {
			t.Fatalf("parameter status %d = %q/%q", 1+i, key, value)
		}
	}

	keyData := messages[4]
	if keyData.kind != 'K' || len(keyData.payload) != 8 {
		t.Fatalf("backend key data = %+v", keyData)
	}
	if binary.BigEndian.Uint32(keyData.payload[0:4]) != 1234 {
		t.Fatalf("backend pid = %d", binary.BigEndian.Uint32(keyData.payload[0:4]))
	}
	if !bytes.Equal(keyData.payload[4:8], []byte{9, 8, 7, 6}) {
		t.Fatalf("backend secret = %v", keyData.payload[4:8])
	}

	ready := messages[5]
	if ready.kind != 'Z' || len(ready.payload) != 1 || ready.payload[0] != 'I' {
		t.Fatalf("ready for query = %+v", ready)
	}
}

func TestWriteParameterStatusesSkipsEmptyKey(t *testing.T) {
	var buffer bytes.Buffer
	if err := writeParameterStatuses(&buffer, map[string]string{"": "ignored", "application_name": "app"}); err != nil {
		t.Fatalf("writeParameterStatuses: %v", err)
	}
	messages := decodeMessages(t, buffer.Bytes())
	if len(messages) != 1 || !bytes.HasPrefix(messages[0].payload, []byte("application_name\x00")) {
		t.Fatalf("messages = %+v", messages)
	}
}

func TestNewCancelTargetCopiesMetadata(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	secret := []byte{1, 2, 3, 4}
	hijacked := &pgconn.HijackedConn{
		Conn:      left,
		PID:       77,
		SecretKey: secret,
		Config:    &pgconn.Config{SSLNegotiation: "direct"},
	}
	target := newCancelTarget(hijacked)
	secret[0] = 9
	hijacked.SecretKey[1] = 9

	if target.pid != 77 || !bytes.Equal(target.secret, []byte{1, 2, 3, 4}) {
		t.Fatalf("target identity = %d/%v", target.pid, target.secret)
	}
	if target.sslNegotiation != "direct" {
		t.Fatalf("ssl negotiation = %q", target.sslNegotiation)
	}
	if target.network == "" || target.address == "" {
		t.Fatalf("target address = %q/%q", target.network, target.address)
	}
}

func TestBuildUpstreamConfigOverridesIdentityAndMergesParams(t *testing.T) {
	base, err := pgx.ParseConfig("postgres://admin:upstream-secret@db.example:5432/postgres?sslmode=disable&application_name=base")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg := buildUpstreamConfig(base, "generated-user", "generated-secret", "target-db", map[string]string{
		"user":             "client-user",
		"database":         "client-db",
		"application_name": "client-app",
		"search_path":      "tenant",
		"_pq_.internal":    "blocked",
	})
	if cfg.User != "generated-user" || cfg.Password != "generated-secret" || cfg.Database != "target-db" {
		t.Fatalf("identity = %q/%q/%q", cfg.User, cfg.Password, cfg.Database)
	}
	if cfg.MaxProtocolVersion != "3.0" {
		t.Fatalf("MaxProtocolVersion = %q, want 3.0", cfg.MaxProtocolVersion)
	}
	if cfg.RuntimeParams["user"] != "" || cfg.RuntimeParams["database"] != "" {
		t.Fatalf("client overrode identity params: %v", cfg.RuntimeParams)
	}
	if _, ok := cfg.RuntimeParams["_pq_.internal"]; ok {
		t.Fatalf("_pq_ parameter was forwarded: %v", cfg.RuntimeParams)
	}
	if cfg.RuntimeParams["application_name"] != "client-app" || cfg.RuntimeParams["search_path"] != "tenant" {
		t.Fatalf("runtime params = %v", cfg.RuntimeParams)
	}
	if base.User != "admin" || base.Database != "postgres" || base.Password != "upstream-secret" {
		t.Fatal("base config was mutated")
	}
}

func TestCancelRouting(t *testing.T) {
	key := cancelKey{pid: 7, secret: "secret"}
	target, packets := newCancelRecorder(t, 7, []byte("secret"))
	server := &Server{cancels: make(map[cancelKey]*cancelSession)}
	session := &cancelSession{key: key, target: target}
	server.registerCancel(session)

	server.handleCancel(key)
	packet := receiveCancelPacket(t, packets)
	pid, secret := decodeCancelPacket(t, packet)
	if pid != 7 || !bytes.Equal(secret, []byte("secret")) {
		t.Fatalf("cancel packet = pid:%d secret:%v", pid, secret)
	}

	server.handleCancel(cancelKey{pid: 8, secret: "unknown"})
	expectNoCancelPacket(t, packets)

	server.unregisterCancel(session)
	server.handleCancel(session.key)
	expectNoCancelPacket(t, packets)
}

func TestCancelReplacementPreservesNewerSession(t *testing.T) {
	server := &Server{cancels: make(map[cancelKey]*cancelSession)}
	key := cancelKey{pid: 9, secret: "s"}
	oldTarget, oldPackets := newCancelRecorder(t, 90, []byte("s"))
	newTarget, newPackets := newCancelRecorder(t, 91, []byte("s"))
	oldSession := &cancelSession{key: key, target: oldTarget}
	newSession := &cancelSession{key: key, target: newTarget}

	server.registerCancel(oldSession)
	server.registerCancel(newSession)
	server.unregisterCancel(oldSession)
	server.handleCancel(key)

	packet := receiveCancelPacket(t, newPackets)
	pid, secret := decodeCancelPacket(t, packet)
	if pid != 91 || !bytes.Equal(secret, []byte("s")) {
		t.Fatalf("cancel packet = pid:%d secret:%v, want new session", pid, secret)
	}
	expectNoCancelPacket(t, oldPackets)
}

func TestServerListenBindsDataBeforeProbe(t *testing.T) {
	server := testServer(t)
	var order []string
	server.listen = func(network, address string) (net.Listener, error) {
		order = append(order, address)
		return &stubListener{addr: stubAddr(address)}, nil
	}
	server.cfg = ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:5432", User: "rw"},
		RO:        &Endpoint{Addr: "127.0.0.1:6543", User: "ro"},
		ProbeAddr: ":7654",
	}
	if err := server.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer server.Close()

	want := []string{"127.0.0.1:5432", "127.0.0.1:6543", ":7654"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("listen order = %v, want %v", order, want)
	}
	if len(server.DataAddrs()) != 2 {
		t.Fatalf("data addrs = %v", server.DataAddrs())
	}
	if server.ProbeAddr() == "" {
		t.Fatal("probe address empty")
	}
}

func TestServerListenProbeFailureClosesDataListeners(t *testing.T) {
	server := testServer(t)
	var listeners []*stubListener
	server.listen = func(network, address string) (net.Listener, error) {
		if address == ":7654" {
			return nil, errors.New("probe unavailable")
		}
		listener := &stubListener{addr: stubAddr(address)}
		listeners = append(listeners, listener)
		return listener, nil
	}
	server.cfg = ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:5432", User: "rw"},
		RO:        &Endpoint{Addr: "127.0.0.1:6543", User: "ro"},
		ProbeAddr: ":7654",
	}
	err := server.Listen()
	if err == nil || !strings.Contains(err.Error(), "probe") {
		t.Fatalf("err = %v, want probe failure", err)
	}
	for i, listener := range listeners {
		if listener.closeCount != 1 {
			t.Fatalf("data listener %d close count = %d, want 1", i, listener.closeCount)
		}
	}
}

func TestServerListenDataFailureDoesNotBindProbe(t *testing.T) {
	server := testServer(t)
	var probeAttempted bool
	server.listen = func(network, address string) (net.Listener, error) {
		if address == ":7654" {
			probeAttempted = true
		}
		if address == "127.0.0.1:5432" {
			return nil, errors.New("data unavailable")
		}
		return &stubListener{addr: stubAddr(address)}, nil
	}
	server.cfg = ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:5432", User: "rw"},
		ProbeAddr: ":7654",
	}
	err := server.Listen()
	if err == nil || !strings.Contains(err.Error(), "data") {
		t.Fatalf("err = %v, want data listener failure", err)
	}
	if probeAttempted {
		t.Fatal("probe listener was attempted after data listener failure")
	}
}

func TestServerServeShutdownClosesListeners(t *testing.T) {
	server, err := NewServer(ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:0", User: "rw", Password: "pw"},
		ProbeAddr: "127.0.0.1:0",
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := server.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	dataAddrs := server.DataAddrs()
	if len(dataAddrs) != 1 {
		t.Fatalf("data addrs = %v", dataAddrs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(ctx) }()

	client, err := net.Dial("tcp", dataAddrs[0])
	if err != nil {
		t.Fatalf("dial data listener: %v", err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write(encryptionRequest(sslRequestCode)); err != nil {
		t.Fatalf("write SSL request: %v", err)
	}
	var response [1]byte
	if _, err := io.ReadFull(client, response[:]); err != nil {
		t.Fatalf("read SSL response: %v", err)
	}
	if response[0] != 'N' {
		t.Fatalf("SSL response = %q, want N", response[0])
	}

	probe, err := net.Dial("tcp", server.ProbeAddr())
	if err != nil {
		t.Fatalf("dial probe listener: %v", err)
	}
	_ = probe.Close()

	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop")
	}

	if _, err := net.DialTimeout("tcp", dataAddrs[0], 200*time.Millisecond); err == nil {
		t.Fatal("data listener still accepts after shutdown")
	}
}

func TestServerServeListenerFailureIsFatal(t *testing.T) {
	server := testServer(t)
	server.listen = func(network, address string) (net.Listener, error) {
		return &failingListener{addr: stubAddr(address), err: errors.New("boom")}, nil
	}
	server.cfg = ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:5432", User: "rw"},
		ProbeAddr: ":7654",
	}
	if err := server.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := server.Serve(ctx)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Serve error = %v, want listener failure", err)
	}
}

func TestReadStartupLimitsNegotiationLoop(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))

	errCh := make(chan error, 1)
	go func() {
		_, err := readStartup(server)
		errCh <- err
	}()

	for i := 0; i < maxNegotiationSteps; i++ {
		writeAndExpectN(t, client, encryptionRequest(sslRequestCode))
	}

	select {
	case err := <-errCh:
		var protocolErr *protocolError
		if !errors.As(err, &protocolErr) {
			t.Fatalf("err = %v, want protocol error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readStartup did not stop negotiating")
	}
}

func TestServerCloseStopsServe(t *testing.T) {
	server, err := NewServer(ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:0", User: "rw", Password: "pw"},
		ProbeAddr: "127.0.0.1:0",
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := server.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- server.Serve(context.Background()) }()
	server.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop after Close")
	}
}

func TestServerHandleConnFullHandshakeAndRelay(t *testing.T) {
	upstreamAddr, upstreamParams, upstreamDone := startFakeUpstream(t)

	server, err := NewServer(ServerConfig{
		Upstream:  "postgres://admin:upstream-secret@" + upstreamAddr + "/postgres?sslmode=disable",
		Database:  "target-db",
		RW:        &Endpoint{Addr: "127.0.0.1:0", User: "generated-user", Password: "generated-secret"},
		ProbeAddr: ":0",
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	client, proxyConn := net.Pipe()
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handleDone := make(chan struct{})
	go func() {
		defer close(handleDone)
		server.handleConn(ctx, proxyConn, *server.cfg.RW)
	}()

	if _, err := client.Write(startupMessage(map[string]string{
		"user":             "client-user",
		"database":         "client-db",
		"application_name": "client-app",
	})); err != nil {
		t.Fatalf("write client startup: %v", err)
	}

	auth := readWireMessage(t, client)
	if auth.kind != 'R' || len(auth.payload) != 4 || binary.BigEndian.Uint32(auth.payload) != 0 {
		t.Fatalf("authentication message = %+v", auth)
	}

	var statusKeys []string
	for {
		message := readWireMessage(t, client)
		if message.kind != 'S' {
			backendKey := message
			if backendKey.kind != 'K' || len(backendKey.payload) != 8 {
				t.Fatalf("backend key data = %+v", backendKey)
			}
			if binary.BigEndian.Uint32(backendKey.payload[0:4]) != 4242 {
				t.Fatalf("backend pid = %d", binary.BigEndian.Uint32(backendKey.payload[0:4]))
			}
			if !bytes.Equal(backendKey.payload[4:8], []byte{1, 2, 3, 4}) {
				t.Fatalf("backend secret = %v", backendKey.payload[4:8])
			}
			break
		}
		key, _, ok := strings.Cut(string(message.payload), "\x00")
		if !ok {
			t.Fatalf("malformed parameter status: %q", message.payload)
		}
		statusKeys = append(statusKeys, key)
	}
	if !reflect.DeepEqual(statusKeys, []string{"client_encoding", "server_version"}) {
		t.Fatalf("parameter status order = %v", statusKeys)
	}

	ready := readWireMessage(t, client)
	if ready.kind != 'Z' || len(ready.payload) != 1 || ready.payload[0] != 'T' {
		t.Fatalf("ready message = %+v, want upstream TxStatus T", ready)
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

	select {
	case params := <-upstreamParams:
		if params["user"] != "generated-user" || params["database"] != "target-db" {
			t.Fatalf("upstream identity params = %v", params)
		}
		if params["application_name"] != "client-app" {
			t.Fatalf("runtime params = %v, want client application_name", params)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not report startup params")
	}

	_ = client.Close()
	select {
	case <-handleDone:
	case <-time.After(5 * time.Second):
		t.Fatal("handleConn did not stop")
	}
	select {
	case <-upstreamDone:
	case <-time.After(5 * time.Second):
		t.Fatal("fake upstream did not stop")
	}
}

func TestCancelRequestReachesUpstream(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake upstream: %v", err)
	}
	defer listener.Close()

	cancelPacket := make(chan []byte, 1)
	upstreamDone := make(chan struct{}, 2)
	go func() {
		first := true
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if first {
				first = false
				go func() {
					defer func() { upstreamDone <- struct{}{} }()
					defer conn.Close()
					packet, err := readStartupPacket(conn, maxStartupPacket)
					if err != nil {
						return
					}
					if _, err := parseStartupParams(packet[8:]); err != nil {
						return
					}
					if err := writeAuthOK(conn); err != nil {
						return
					}
					if err := writeParameterStatuses(conn, map[string]string{"server_version": "17.0"}); err != nil {
						return
					}
					if err := writeBackendKeyData(conn, 4242, []byte{1, 2, 3, 4}); err != nil {
						return
					}
					if err := writeReadyForQuery(conn, 'T'); err != nil {
						return
					}
					_, _ = io.Copy(io.Discard, conn)
				}()
				continue
			}
			packet := make([]byte, 16)
			if _, err := io.ReadFull(conn, packet); err == nil {
				cancelPacket <- append([]byte(nil), packet...)
			}
			_ = conn.Close()
			upstreamDone <- struct{}{}
			return
		}
	}()

	server, err := NewServer(ServerConfig{
		Upstream:  "postgres://admin:upstream-secret@" + listener.Addr().String() + "/postgres?sslmode=disable",
		Database:  "target-db",
		RW:        &Endpoint{Addr: "127.0.0.1:0", User: "generated-user", Password: "generated-secret"},
		ProbeAddr: ":0",
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, proxyConn := net.Pipe()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	mainDone := make(chan struct{})
	go func() {
		defer close(mainDone)
		server.handleConn(ctx, proxyConn, *server.cfg.RW)
	}()
	if _, err := client.Write(startupMessage(map[string]string{
		"user":     "client-user",
		"database": "client-db",
	})); err != nil {
		t.Fatalf("write client startup: %v", err)
	}
	readHandshakeMessages(t, client)

	cancelClient, cancelProxy := net.Pipe()
	_ = cancelClient.SetDeadline(time.Now().Add(5 * time.Second))
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		server.handleConn(ctx, cancelProxy, *server.cfg.RW)
	}()
	packet := make([]byte, 16)
	binary.BigEndian.PutUint32(packet[0:4], 16)
	binary.BigEndian.PutUint32(packet[4:8], cancelRequestCode)
	binary.BigEndian.PutUint32(packet[8:12], 4242)
	copy(packet[12:16], []byte{1, 2, 3, 4})
	if _, err := cancelClient.Write(packet); err != nil {
		t.Fatalf("write cancel request: %v", err)
	}

	select {
	case got := <-cancelPacket:
		if binary.BigEndian.Uint32(got[4:8]) != cancelRequestCode {
			t.Fatalf("cancel packet code = %d", binary.BigEndian.Uint32(got[4:8]))
		}
		if binary.BigEndian.Uint32(got[8:12]) != 4242 || !bytes.Equal(got[12:16], []byte{1, 2, 3, 4}) {
			t.Fatalf("cancel packet = %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not receive cancel request")
	}

	select {
	case <-cancelDone:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel handler did not stop")
	}

	_ = client.Close()
	_ = cancelClient.Close()
	select {
	case <-mainDone:
	case <-time.After(5 * time.Second):
		t.Fatal("main handler did not stop")
	}
	for i := 0; i < 2; i++ {
		select {
		case <-upstreamDone:
		case <-time.After(5 * time.Second):
			t.Fatal("fake upstream did not stop")
		}
	}
}

func readHandshakeMessages(t *testing.T, conn net.Conn) {
	t.Helper()
	auth := readWireMessage(t, conn)
	if auth.kind != 'R' {
		t.Fatalf("first message = %c, want R", auth.kind)
	}
	for {
		message := readWireMessage(t, conn)
		switch message.kind {
		case 'S':
			continue
		case 'K':
			ready := readWireMessage(t, conn)
			if ready.kind != 'Z' {
				t.Fatalf("message after backend key = %c, want Z", ready.kind)
			}
			return
		default:
			t.Fatalf("unexpected handshake message %c", message.kind)
		}
	}
}

func startFakeUpstream(t *testing.T) (string, <-chan map[string]string, <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake upstream: %v", err)
	}
	paramsCh := make(chan map[string]string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer listener.Close()
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		packet, err := readStartupPacket(conn, maxStartupPacket)
		if err != nil {
			t.Errorf("fake upstream read startup: %v", err)
			return
		}
		params, err := parseStartupParams(packet[8:])
		if err != nil {
			t.Errorf("fake upstream parse startup: %v", err)
			return
		}
		paramsCh <- params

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
		if _, err := io.ReadFull(conn, buffer); err != nil {
			return
		}
		_, _ = conn.Write(buffer)
	}()
	return listener.Addr().String(), paramsCh, done
}

func readWireMessage(t *testing.T, reader io.Reader) wireMessage {
	t.Helper()
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		t.Fatalf("read message header: %v", err)
	}
	length := int(binary.BigEndian.Uint32(header[1:5]))
	if length < 4 {
		t.Fatalf("invalid message length %d", length)
	}
	payload := make([]byte, length-4)
	if _, err := io.ReadFull(reader, payload); err != nil {
		t.Fatalf("read message payload: %v", err)
	}
	return wireMessage{kind: header[0], payload: payload}
}

func testTLSCertificate(t *testing.T) (tls.Certificate, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "proxy-cancel-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certificate := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}
	clientConfig := &tls.Config{InsecureSkipVerify: true} // test-only self-signed certificate
	return certificate, clientConfig
}

func newCancelRecorder(t *testing.T, pid uint32, secret []byte) (cancelTarget, <-chan []byte) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen cancel recorder: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	packets := make(chan []byte, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			packet, err := readCancelPacketFromConn(conn)
			_ = conn.Close()
			if err == nil {
				packets <- packet
			}
		}
	}()
	return cancelTarget{
		network: "tcp",
		address: listener.Addr().String(),
		pid:     pid,
		secret:  append([]byte(nil), secret...),
	}, packets
}

func readCancelPacketFromConn(conn net.Conn) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint32(header[:]))
	if length < 12 || length > 12+maxCancelSecret {
		return nil, errors.New("invalid cancel packet length")
	}
	packet := make([]byte, length)
	copy(packet, header[:])
	if _, err := io.ReadFull(conn, packet[4:]); err != nil {
		return nil, err
	}
	return packet, nil
}

func decodeCancelPacket(t *testing.T, packet []byte) (uint32, []byte) {
	t.Helper()
	if len(packet) < 12 {
		t.Fatalf("cancel packet too short: %v", packet)
	}
	if binary.BigEndian.Uint32(packet[4:8]) != cancelRequestCode {
		t.Fatalf("cancel packet code = %d", binary.BigEndian.Uint32(packet[4:8]))
	}
	return binary.BigEndian.Uint32(packet[8:12]), packet[12:]
}

func receiveCancelPacket(t *testing.T, packets <-chan []byte) []byte {
	t.Helper()
	select {
	case packet := <-packets:
		return packet
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for cancel packet")
		return nil
	}
}

func expectNoCancelPacket(t *testing.T, packets <-chan []byte) {
	t.Helper()
	select {
	case packet := <-packets:
		t.Fatalf("unexpected cancel packet: %v", packet)
	case <-time.After(100 * time.Millisecond):
	}
}

func testServer(t *testing.T) *Server {
	t.Helper()
	server, err := NewServer(ServerConfig{
		Upstream:  "postgres://admin:secret@db:5432/postgres",
		Database:  "app",
		RW:        &Endpoint{Addr: "127.0.0.1:5432", User: "rw"},
		ProbeAddr: ":7654",
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return server
}

type stubAddr string

func (a stubAddr) Network() string { return "tcp" }
func (a stubAddr) String() string  { return string(a) }

type stubListener struct {
	addr       stubAddr
	closed     bool
	closeCount int
}

func (l *stubListener) Accept() (net.Conn, error) {
	if l.closed {
		return nil, net.ErrClosed
	}
	return nil, errors.New("accept not implemented")
}
func (l *stubListener) Close() error {
	l.closed = true
	l.closeCount++
	return nil
}
func (l *stubListener) Addr() net.Addr { return l.addr }

type failingListener struct {
	addr stubAddr
	err  error
}

func (l *failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l *failingListener) Close() error              { return nil }
func (l *failingListener) Addr() net.Addr            { return l.addr }

func encryptionRequest(code uint32) []byte {
	packet := make([]byte, 8)
	binary.BigEndian.PutUint32(packet[0:4], 8)
	binary.BigEndian.PutUint32(packet[4:8], code)
	return packet
}

func startupMessage(params map[string]string) []byte {
	return startupMessageWithVersion(protocolVersion30, params)
}

func startupMessageWithVersion(version uint32, params map[string]string) []byte {
	body := make([]byte, 0, 64)
	for key, value := range params {
		body = append(body, key...)
		body = append(body, 0)
		body = append(body, value...)
		body = append(body, 0)
	}
	body = append(body, 0)
	packet := make([]byte, 0, 8+len(body))
	packet = binary.BigEndian.AppendUint32(packet, uint32(8+len(body)))
	packet = binary.BigEndian.AppendUint32(packet, version)
	packet = append(packet, body...)
	return packet
}

func writeAndExpectN(t *testing.T, conn net.Conn, packet []byte) {
	t.Helper()
	if _, err := conn.Write(packet); err != nil {
		t.Fatalf("write negotiation packet: %v", err)
	}
	var response [1]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil {
		t.Fatalf("read negotiation response: %v", err)
	}
	if response[0] != 'N' {
		t.Fatalf("negotiation response = %q, want N", response[0])
	}
}

type wireMessage struct {
	kind    byte
	payload []byte
}

func decodeMessages(t *testing.T, data []byte) []wireMessage {
	t.Helper()
	var messages []wireMessage
	for len(data) > 0 {
		if len(data) < 5 {
			t.Fatalf("truncated message header: %v", data)
		}
		length := int(binary.BigEndian.Uint32(data[1:5]))
		if length < 4 || len(data) < 1+length {
			t.Fatalf("invalid message length %d for %d bytes", length, len(data))
		}
		messages = append(messages, wireMessage{kind: data[0], payload: data[5 : 1+length]})
		data = data[1+length:]
	}
	return messages
}
