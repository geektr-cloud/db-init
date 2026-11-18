package proxy

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

// cancelTarget is the upstream endpoint and backend identity needed to issue a
// PostgreSQL CancelRequest after the primary connection has been hijacked.
type cancelTarget struct {
	network        string
	address        string
	pid            uint32
	secret         []byte
	tlsConfig      *tls.Config
	sslNegotiation string
}

func newCancelTarget(hijacked *pgconn.HijackedConn) cancelTarget {
	target := cancelTarget{
		pid:    hijacked.PID,
		secret: append([]byte(nil), hijacked.SecretKey...),
	}
	if hijacked.Conn != nil {
		if remote := hijacked.Conn.RemoteAddr(); remote != nil {
			target.network = remote.Network()
			target.address = remote.String()
		}
	}
	if hijacked.Config != nil {
		target.sslNegotiation = hijacked.Config.SSLNegotiation
	}
	target.tlsConfig = hijacked.TLSConfig
	return target
}

// cancel dials a fresh upstream connection and writes an encoded CancelRequest.
// It never touches the hijacked primary connection.
func (t cancelTarget) cancel(ctx context.Context) error {
	if t.network == "" || t.address == "" {
		return errors.New("cancel target address is empty")
	}

	dialer := net.Dialer{}
	rawConn, err := dialer.DialContext(ctx, t.network, t.address)
	if err != nil {
		return fmt.Errorf("dial cancel target: %w", err)
	}
	defer rawConn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	}

	conn := net.Conn(rawConn)
	if t.tlsConfig != nil {
		if strings.EqualFold(t.sslNegotiation, "direct") {
			tlsConn := tls.Client(rawConn, t.tlsConfig)
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				return fmt.Errorf("cancel TLS handshake: %w", err)
			}
			conn = tlsConn
		} else {
			if err := writeSSLRequest(rawConn); err != nil {
				return err
			}
			var response [1]byte
			if _, err := io.ReadFull(rawConn, response[:]); err != nil {
				return fmt.Errorf("read cancel TLS response: %w", err)
			}
			if response[0] != 'S' {
				return errors.New("upstream refused TLS for cancel request")
			}
			tlsConn := tls.Client(rawConn, t.tlsConfig)
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				return fmt.Errorf("cancel TLS handshake: %w", err)
			}
			conn = tlsConn
		}
	}

	packet, err := (&pgproto3.CancelRequest{
		ProcessID: t.pid,
		SecretKey: t.secret,
	}).Encode(nil)
	if err != nil {
		return fmt.Errorf("encode cancel request: %w", err)
	}
	if _, err := conn.Write(packet); err != nil {
		return fmt.Errorf("write cancel request: %w", err)
	}
	return nil
}

func writeSSLRequest(conn net.Conn) error {
	var request [8]byte
	binary.BigEndian.PutUint32(request[0:4], 8)
	binary.BigEndian.PutUint32(request[4:8], sslRequestCode)
	if _, err := conn.Write(request[:]); err != nil {
		return fmt.Errorf("write cancel SSL request: %w", err)
	}
	return nil
}
