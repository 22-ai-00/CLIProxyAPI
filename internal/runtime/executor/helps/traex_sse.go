package helps

import (
	"bufio"
	"bytes"
	"io"
	"strings"
)

const traexSSEScannerMaxBytes = 52_428_800 // 50 MiB

// TraexSSEEvent is one Server-Sent Event frame emitted by TRAE's llm_raw_chat endpoint.
type TraexSSEEvent struct {
	Event string
	Data  []byte
}

// TraexSSEReader decodes SSE frames sequentially from an io.Reader.
type TraexSSEReader struct {
	scanner *bufio.Scanner
	eof     bool
}

// NewTraexSSEReader creates a streaming SSE reader over r.
func NewTraexSSEReader(r io.Reader) *TraexSSEReader {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, traexSSEScannerMaxBytes)
	return &TraexSSEReader{scanner: scanner}
}

// Next returns the next non-empty SSE frame, or io.EOF when the stream ends.
func (r *TraexSSEReader) Next() (TraexSSEEvent, error) {
	if r.eof {
		return TraexSSEEvent{}, io.EOF
	}
	var eventName string
	var dataLines [][]byte

	for r.scanner.Scan() {
		line := bytes.TrimSuffix(r.scanner.Bytes(), []byte("\r"))
		if len(line) == 0 {
			if eventName != "" || len(dataLines) > 0 {
				return TraexSSEEvent{
					Event: eventName,
					Data:  bytes.Join(dataLines, []byte("\n")),
				}, nil
			}
			continue
		}
		if bytes.HasPrefix(line, []byte(":")) {
			continue
		}
		if bytes.HasPrefix(line, []byte("event:")) {
			eventName = strings.TrimSpace(string(line[len("event:"):]))
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			payload := line[len("data:"):]
			if len(payload) > 0 && payload[0] == ' ' {
				payload = payload[1:]
			}
			dataLines = append(dataLines, bytes.Clone(payload))
			continue
		}
		if bytes.HasPrefix(line, []byte("id:")) || bytes.HasPrefix(line, []byte("retry:")) {
			continue
		}
		// Handle unexpected raw JSON error bodies sent with HTTP 200 without SSE framing.
		trimmed := bytes.TrimSpace(line)
		if eventName == "" && len(dataLines) == 0 && (bytes.HasPrefix(trimmed, []byte("{")) || bytes.HasPrefix(trimmed, []byte("["))) {
			return TraexSSEEvent{
				Event: "error",
				Data:  bytes.Clone(trimmed),
			}, nil
		}
	}

	r.eof = true
	if err := r.scanner.Err(); err != nil {
		return TraexSSEEvent{}, err
	}
	if eventName != "" || len(dataLines) > 0 {
		return TraexSSEEvent{
			Event: eventName,
			Data:  bytes.Join(dataLines, []byte("\n")),
		}, nil
	}
	return TraexSSEEvent{}, io.EOF
}
