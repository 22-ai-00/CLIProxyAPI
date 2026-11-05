package helps

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// kiroMaxEventSize bounds a single AWS event-stream frame (16 MiB).
const kiroMaxEventSize = 16 << 20

// KiroEvent is one decoded AWS event-stream message.
type KiroEvent struct {
	// MessageType is the ":message-type" header ("event", "exception" or "error").
	MessageType string
	// EventType is the ":event-type" header for events, or the
	// ":exception-type" / ":error-code" header for failures.
	EventType string
	// Payload is the raw frame payload (JSON for Kiro).
	Payload []byte
}

// KiroEventReader decodes the binary application/vnd.amazon.eventstream
// framing used by the Kiro generateAssistantResponse endpoint.
type KiroEventReader struct {
	r *bufio.Reader
}

// NewKiroEventReader wraps r with an event-stream decoder.
func NewKiroEventReader(r io.Reader) *KiroEventReader {
	return &KiroEventReader{r: bufio.NewReaderSize(r, 64<<10)}
}

// Next returns the next event, or io.EOF at a clean end of stream.
func (d *KiroEventReader) Next() (KiroEvent, error) {
	var prelude [12]byte
	n, err := io.ReadFull(d.r, prelude[:])
	if err != nil {
		if errors.Is(err, io.EOF) && n == 0 {
			return KiroEvent{}, io.EOF
		}
		return KiroEvent{}, fmt.Errorf("kiro event stream: truncated prelude: %w", err)
	}
	totalLen := binary.BigEndian.Uint32(prelude[0:4])
	headersLen := binary.BigEndian.Uint32(prelude[4:8])
	if crc32.ChecksumIEEE(prelude[0:8]) != binary.BigEndian.Uint32(prelude[8:12]) {
		return KiroEvent{}, errors.New("kiro event stream: prelude checksum mismatch")
	}
	if totalLen < 16 || totalLen > kiroMaxEventSize || uint64(headersLen)+16 > uint64(totalLen) {
		return KiroEvent{}, fmt.Errorf("kiro event stream: invalid frame lengths total=%d headers=%d", totalLen, headersLen)
	}
	frame := make([]byte, totalLen)
	copy(frame, prelude[:])
	if _, err = io.ReadFull(d.r, frame[12:]); err != nil {
		return KiroEvent{}, fmt.Errorf("kiro event stream: truncated frame: %w", err)
	}
	if crc32.ChecksumIEEE(frame[:totalLen-4]) != binary.BigEndian.Uint32(frame[totalLen-4:]) {
		return KiroEvent{}, errors.New("kiro event stream: message checksum mismatch")
	}
	headers, err := parseKiroEventHeaders(frame[12 : 12+headersLen])
	if err != nil {
		return KiroEvent{}, err
	}
	ev := KiroEvent{
		MessageType: headers[":message-type"],
		Payload:     frame[12+headersLen : totalLen-4],
	}
	switch ev.MessageType {
	case "exception":
		ev.EventType = headers[":exception-type"]
	case "error":
		ev.EventType = headers[":error-code"]
	default:
		ev.EventType = headers[":event-type"]
	}
	return ev, nil
}

// parseKiroEventHeaders decodes event-stream headers, keeping string values.
func parseKiroEventHeaders(b []byte) (map[string]string, error) {
	headers := make(map[string]string, 4)
	for i := 0; i < len(b); {
		nameLen := int(b[i])
		i++
		if i+nameLen+1 > len(b) {
			return nil, errors.New("kiro event stream: malformed header name")
		}
		name := string(b[i : i+nameLen])
		i += nameLen
		valueType := b[i]
		i++
		var size int
		switch valueType {
		case 0, 1: // bool true / false
			size = 0
		case 2: // byte
			size = 1
		case 3: // int16
			size = 2
		case 4: // int32
			size = 4
		case 5, 8: // int64, timestamp
			size = 8
		case 9: // uuid
			size = 16
		case 6, 7: // bytes, string
			if i+2 > len(b) {
				return nil, errors.New("kiro event stream: malformed header value length")
			}
			size = int(binary.BigEndian.Uint16(b[i : i+2]))
			i += 2
			if i+size > len(b) {
				return nil, errors.New("kiro event stream: malformed header value")
			}
			if valueType == 7 {
				headers[name] = string(b[i : i+size])
			}
		default:
			return nil, fmt.Errorf("kiro event stream: unknown header type %d", valueType)
		}
		if i+size > len(b) {
			return nil, errors.New("kiro event stream: malformed header value")
		}
		i += size
	}
	return headers, nil
}
