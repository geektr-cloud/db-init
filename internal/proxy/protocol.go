package proxy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"time"
)

const (
	protocolVersion30 = 196608

	sslRequestCode    = 80877103
	gssEncRequestCode = 80877104
	cancelRequestCode = 80877102

	maxStartupPacket    = 64 * 1024
	maxNegotiationSteps = 8
	handshakeTimeout    = 30 * time.Second
	cancelTimeout       = 5 * time.Second

	minCancelSecret = 4
	maxCancelSecret = 256
)

type cancelKey struct {
	pid    uint32
	secret string
}

type startupResult struct {
	params    map[string]string
	cancelKey *cancelKey
}

type protocolError struct {
	code    string
	message string
}

func (e *protocolError) Error() string { return e.message }

func newProtocolError(code, message string) error {
	return &protocolError{code: code, message: message}
}

// readStartup reads startup packets until it sees a regular startup message, a
// cancellation request, or an unrecoverable protocol error. SSL and GSSAPI
// encryption negotiation is rejected and the client may retry.
func readStartup(conn net.Conn) (startupResult, error) {
	for step := 0; step < maxNegotiationSteps; step++ {
		packet, err := readStartupPacket(conn, maxStartupPacket)
		if err != nil {
			return startupResult{}, err
		}
		if len(packet) < 8 {
			return startupResult{}, newProtocolError("08P01", "startup packet too short")
		}

		code := binary.BigEndian.Uint32(packet[4:8])
		switch code {
		case sslRequestCode, gssEncRequestCode:
			if len(packet) != 8 {
				return startupResult{}, newProtocolError("08P01", "malformed encryption negotiation packet")
			}
			if _, err := conn.Write([]byte{'N'}); err != nil {
				return startupResult{}, err
			}
		case cancelRequestCode:
			if len(packet) < 16 || len(packet) > 16+maxCancelSecret {
				return startupResult{}, newProtocolError("08P01", "malformed cancel request length")
			}
			secret := packet[12:]
			if len(secret) < minCancelSecret || len(secret) > maxCancelSecret {
				return startupResult{}, newProtocolError("08P01", "malformed cancel request secret")
			}
			key := cancelKey{
				pid:    binary.BigEndian.Uint32(packet[8:12]),
				secret: string(secret),
			}
			return startupResult{cancelKey: &key}, nil
		default:
			major := code >> 16
			minor := code & 0xffff
			if major != 3 || minor != 0 {
				return startupResult{}, newProtocolError("0A000", fmt.Sprintf("unsupported protocol version %d.%d", major, minor))
			}
			params, err := parseStartupParams(packet[8:])
			if err != nil {
				return startupResult{}, err
			}
			return startupResult{params: params}, nil
		}
	}
	return startupResult{}, newProtocolError("08P01", "too many encryption negotiation attempts")
}

func readStartupPacket(conn net.Conn, maxSize int) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint32(header[:]))
	if length < 8 {
		return nil, newProtocolError("08P01", "startup packet length is invalid")
	}
	if length > maxSize {
		return nil, newProtocolError("08P01", "startup packet is too large")
	}
	packet := make([]byte, length)
	copy(packet, header[:])
	if _, err := io.ReadFull(conn, packet[4:]); err != nil {
		return nil, err
	}
	return packet, nil
}

func parseStartupParams(payload []byte) (map[string]string, error) {
	params := make(map[string]string)
	for i := 0; i < len(payload); {
		if payload[i] == 0 {
			return params, nil
		}
		key, next, err := readCString(payload, i)
		if err != nil {
			return nil, err
		}
		if key == "" {
			return nil, newProtocolError("08P01", "startup parameter name is empty")
		}
		value, nextValue, err := readCString(payload, next)
		if err != nil {
			return nil, err
		}
		params[key] = value
		i = nextValue
	}
	return params, nil
}

func readCString(payload []byte, start int) (string, int, error) {
	for i := start; i < len(payload); i++ {
		if payload[i] == 0 {
			return string(payload[start:i]), i + 1, nil
		}
	}
	return "", 0, newProtocolError("08P01", "unterminated startup parameter")
}

func writeAuthOK(w io.Writer) error {
	_, err := w.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 0})
	return err
}

func writeParameterStatuses(w io.Writer, params map[string]string) error {
	keys := make([]string, 0, len(params))
	for key := range params {
		if key == "" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		value := params[key]
		message := make([]byte, 0, 1+4+len(key)+1+len(value)+1)
		message = append(message, 'S')
		message = binary.BigEndian.AppendUint32(message, uint32(4+len(key)+1+len(value)+1))
		message = append(message, key...)
		message = append(message, 0)
		message = append(message, value...)
		message = append(message, 0)
		if _, err := w.Write(message); err != nil {
			return err
		}
	}
	return nil
}

func writeBackendKeyData(w io.Writer, pid uint32, secret []byte) error {
	message := make([]byte, 0, 1+8+len(secret))
	message = append(message, 'K')
	message = binary.BigEndian.AppendUint32(message, uint32(8+len(secret)))
	message = binary.BigEndian.AppendUint32(message, pid)
	message = append(message, secret...)
	_, err := w.Write(message)
	return err
}

func writeReadyForQuery(w io.Writer, status byte) error {
	_, err := w.Write([]byte{'Z', 0, 0, 0, 5, status})
	return err
}

func writeErrorResponse(w io.Writer, code, message string) error {
	body := make([]byte, 0, len(code)+len(message)+16)
	body = append(body, 'S')
	body = append(body, "FATAL"...)
	body = append(body, 0)
	body = append(body, 'V')
	body = append(body, "FATAL"...)
	body = append(body, 0)
	body = append(body, 'C')
	body = append(body, code...)
	body = append(body, 0)
	body = append(body, 'M')
	body = append(body, message...)
	body = append(body, 0)
	body = append(body, 0)

	response := make([]byte, 0, 1+4+len(body))
	response = append(response, 'E')
	response = binary.BigEndian.AppendUint32(response, uint32(4+len(body)))
	response = append(response, body...)
	_, err := w.Write(response)
	return err
}

func isClosedError(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}
