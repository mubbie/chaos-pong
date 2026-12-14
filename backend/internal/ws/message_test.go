package ws

import (
	"encoding/json"
	"testing"
)

func TestMarshalEnvelopeRoundTrip(t *testing.T) {
	for _, typ := range []string{"game_state", "weird \"type\"\n", ""} {
		data, err := MarshalEnvelope(typ, map[string]any{"x": 1.5, "s": "<b>"})
		if err != nil {
			t.Fatal(err)
		}
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		var p struct {
			X float64
			S string
		}
		if env.Type != typ || json.Unmarshal(env.Payload, &p) != nil || p.X != 1.5 || p.S != "<b>" {
			t.Fatalf("round trip of %q gave %s", typ, data)
		}
	}
	if _, err := MarshalEnvelope("x", func() {}); err == nil {
		t.Fatal("unencodable payload accepted")
	}
}
