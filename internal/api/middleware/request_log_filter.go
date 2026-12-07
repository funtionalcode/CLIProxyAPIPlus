package middleware

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
)

const maxRequestLogWebsocketFrameBytes = 1 << 20

// RequestLogFilterState provides a live, concurrency-safe snapshot of detailed
// request-log selectors.
type RequestLogFilterState struct {
	mu        sync.RWMutex
	models    []string
	usernames []string
}

func NewRequestLogFilterState(models, usernames []string) *RequestLogFilterState {
	state := &RequestLogFilterState{}
	state.Set(models, usernames)
	return state
}

func (s *RequestLogFilterState) Set(models, usernames []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.models = slices.Clone(models)
	s.usernames = slices.Clone(usernames)
	s.mu.Unlock()
}

func (s *RequestLogFilterState) snapshot() ([]string, []string) {
	if s == nil {
		return nil, nil
	}
	s.mu.RLock()
	models := slices.Clone(s.models)
	usernames := slices.Clone(s.usernames)
	s.mu.RUnlock()
	return models, usernames
}

func requestLogWebsocketModelMatches(source *logging.FileBodySource, timeline []byte, models []string) bool {
	seenCreate := false
	currentModel := ""
	check := func(payload []byte) bool {
		if !ojson.ValidBytes(payload) {
			return false
		}
		typeResult := ojson.GetBytesNoCopy(payload, "type")
		if typeResult.Type != ojson.String {
			return false
		}
		switch typeResult.String() {
		case "response.create":
			modelResult := ojson.GetBytesNoCopy(payload, "model")
			if modelResult.Type != ojson.String || !slices.Contains(models, modelResult.String()) {
				return false
			}
			currentModel = modelResult.String()
			seenCreate = true
		case "response.append":
			if !seenCreate {
				return false
			}
			if modelResult := ojson.GetBytesNoCopy(payload, "model"); modelResult.Exists() {
				if modelResult.Type != ojson.String || !slices.Contains(models, modelResult.String()) {
					return false
				}
				currentModel = modelResult.String()
			}
		case "response.interrupt":
			return true
		default:
			return false
		}
		return currentModel != ""
	}

	if source != nil && source.HasPayload() {
		for _, path := range source.Paths() {
			file, errOpen := os.Open(path)
			if errOpen != nil {
				return false
			}
			errScan := scanRequestLogWebsocketPart(bufio.NewReaderSize(file, 4096), check)
			_ = file.Close()
			if errScan != nil {
				return false
			}
		}
		return seenCreate
	}

	for remaining := timeline; len(remaining) > 0; {
		eventIndex := bytes.Index(remaining, []byte("Event: websocket."))
		if eventIndex < 0 {
			break
		}
		eventStart := eventIndex + len("Event: websocket.")
		lineEnd := bytes.IndexByte(remaining[eventStart:], '\n')
		if lineEnd < 0 {
			return false
		}
		eventType := string(remaining[eventStart : eventStart+lineEnd])
		payloadStart := eventStart + lineEnd + 1
		payloadEnd := bytes.Index(remaining[payloadStart:], []byte("\nTimestamp: "))
		if payloadEnd < 0 {
			payloadEnd = len(remaining) - payloadStart
		}
		if eventType == "request" && !check(bytes.TrimSpace(remaining[payloadStart:payloadStart+payloadEnd])) {
			return false
		}
		remaining = remaining[payloadStart+payloadEnd:]
	}
	return seenCreate
}

func scanRequestLogWebsocketPart(reader *bufio.Reader, check func([]byte) bool) error {
	pendingTimestamp := false
	for {
		if !pendingTimestamp {
			line, prefix, errRead := reader.ReadLine()
			if errRead == io.EOF && len(line) == 0 {
				return nil
			}
			if errRead != nil || prefix || !bytes.HasPrefix(line, []byte("Timestamp: ")) {
				return io.ErrUnexpectedEOF
			}
		}
		pendingTimestamp = false
		eventLine, prefix, errRead := reader.ReadLine()
		if errRead != nil || prefix || !bytes.HasPrefix(eventLine, []byte("Event: websocket.")) {
			return io.ErrUnexpectedEOF
		}
		isRequest := bytes.Equal(eventLine, []byte("Event: websocket.request"))
		var payload bytes.Buffer
		for {
			line, prefix, errLine := reader.ReadLine()
			if errLine == io.EOF && len(line) == 0 {
				if isRequest && !check(bytes.TrimSpace(payload.Bytes())) {
					return io.ErrUnexpectedEOF
				}
				return nil
			}
			if errLine != nil {
				return errLine
			}
			if !prefix && bytes.HasPrefix(line, []byte("Timestamp: ")) {
				if isRequest && !check(bytes.TrimSpace(payload.Bytes())) {
					return io.ErrUnexpectedEOF
				}
				pendingTimestamp = true
				break
			}
			if isRequest {
				if payload.Len()+len(line)+1 > maxRequestLogWebsocketFrameBytes {
					return io.ErrUnexpectedEOF
				}
				payload.Write(line)
				if !prefix {
					payload.WriteByte('\n')
				}
			}
		}
	}
}
