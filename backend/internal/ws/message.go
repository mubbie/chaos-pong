package ws

import "encoding/json"

// Envelope is the top-level JSON wrapper for all WebSocket messages.
// Two-phase deserialization: read Type first, then decode Payload based on type.
type Envelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// ParseEnvelope unmarshals raw bytes into an Envelope.
func ParseEnvelope(data []byte) (Envelope, error) {
	var env Envelope
	err := json.Unmarshal(data, &env)
	return env, err
}

// MarshalEnvelope creates JSON bytes from a type string and payload.
// The payload is encoded once and spliced into the envelope; marshalling an
// Envelope would re-scan and copy the already-encoded payload, which is the
// game state sent 60 times a second to every player and spectator.
func MarshalEnvelope(msgType string, payload interface{}) ([]byte, error) {
	t, err := quoteType(msgType)
	if err != nil {
		return nil, err
	}
	p, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(`{"type":,"payload":}`)+len(t)+len(p))
	out = append(out, `{"type":`...)
	out = append(out, t...)
	out = append(out, `,"payload":`...)
	out = append(out, p...)
	return append(out, '}'), nil
}

// quoteType JSON-quotes a message type. Types are short internal names, so
// the common case skips the encoder (and its allocation).
func quoteType(msgType string) ([]byte, error) {
	for i := 0; i < len(msgType); i++ {
		if c := msgType[i]; !(c == '_' || c >= 'a' && c <= 'z') {
			return json.Marshal(msgType)
		}
	}
	return []byte(`"` + msgType + `"`), nil
}
