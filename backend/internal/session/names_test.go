package session

import (
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/mubbie/chaos-pong/backend/internal/ws"
	"github.com/rivo/uniseg"
)

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"  Sam  ":                         "Sam",
		"Sam\n[manager] forged log line":  "Sam[manager] for",
		"a\u202eevil":                     "aevil",
		"zero\u200bwidth":                 "zerowidth",
		strings.Repeat("é", 40):           strings.Repeat("é", 16),
		"\t\r\n":                          "",
		"日本語の名前":                          "日本語の名前",
		"\x00\x01\x7f":                    "",
		"🏓 Pong Master 🏓 extra long text": "🏓 Pong Master 🏓 ",
	} {
		if got := cleanName(in); got != strings.TrimSpace(want) {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, strings.TrimSpace(want))
		}
	}
}

// Names made of joined emoji, flags, skin tones and scripts that need
// zero-width joiners survive intact, and the length cut never splits what
// a reader sees as one character.
func TestCleanNameKeepsGraphemes(t *testing.T) {
	keep := []string{
		"👨\u200d👩\u200d👧 family",
		"👩\u200d💻 dev",
		"🏳️\u200d🌈",
		"👍🏽 ok",
		"🇳🇬🇬🇧",
		"می\u200cخواهم", // Persian with a zero-width non-joiner
		"क्\u200dष",     // Devanagari with a zero-width joiner
		"Zoë",
		"Zoe\u0308", // e + combining diaeresis
	}
	for _, in := range keep {
		if got := cleanName(in); got != in {
			t.Errorf("cleanName(%q) = %q, want it unchanged", in, got)
		}
	}

	for in, want := range map[string]string{
		// Cut at 16 characters, not 16 code points.
		strings.Repeat("🇳🇬", 20):         strings.Repeat("🇳🇬", 16),
		strings.Repeat("👍🏽", 20):         strings.Repeat("👍🏽", 16),
		strings.Repeat("e\u0301", 20):    strings.Repeat("e\u0301", 16),
		"abcdefghijklmno👨\u200d👩\u200d👧": "abcdefghijklmno👨\u200d👩\u200d👧",
		// Long joined sequences stop at the byte cap, between characters.
		strings.Repeat("👨🏻\u200d👩🏻\u200d👧🏻\u200d👦🏻", 5): strings.Repeat("👨🏻\u200d👩🏻\u200d👧🏻\u200d👦🏻", 3),
		// Joiners only between two characters.
		"\u200dSam\u200d":     "Sam",
		"Sam\u200d \u200dLee": "Sam Lee",
		"\u200c\u200d\u200c":  "",
		"a\u200d\u200db":      "ab",
		// Line and paragraph separators, bidi and tag characters.
		"Sam\u2028Lee\u2029": "SamLee",
		"\u202eevil\u2066":   "evil",
		"tag\U000E0041":      "tag",
		"\u3164\u115f":       "",
		// Invisible characters do not hide leading spaces from trimming.
		"\u200b" + strings.Repeat(" ", 16) + "Bob": "Bob",
		"\u2028   Bob   \u200b":                    "Bob",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A name whose first character is longer than the byte cap is cut between
// code points rather than dropped, and runs of combining marks are capped.
func TestCleanNameLongFirstCharacter(t *testing.T) {
	zalgo := "a" + strings.Repeat("\u0301", 70)
	if got, want := cleanName(zalgo), "a"+strings.Repeat("\u0301", maxMarkRun); got != want {
		t.Errorf("cleanName(a + 70 marks) = %q, want a + %d marks", got, maxMarkRun)
	}
	if got := cleanName("Bob " + zalgo); got != "Bob a"+strings.Repeat("\u0301", maxMarkRun) {
		t.Errorf("cleanName(Bob + zalgo) = %q", got)
	}
	chain := strings.Repeat("👨\u200d", 20) + "👨" // one 144-byte character
	got := cleanName(chain)
	if got == "" || len(got) > maxNameBytes || !strings.HasPrefix(chain, got) || strings.HasSuffix(got, "\u200d") {
		t.Errorf("cleanName(long joined emoji) = %q", got)
	}
	jamo := strings.Repeat("\u1100", 60) + "\u1161" // one 183-byte Hangul syllable
	if got := cleanName(jamo); got == "" || len(got) > maxNameBytes {
		t.Errorf("cleanName(long jamo syllable) = %q", got)
	}
}

// longestMarkRun returns the longest run of combining marks in s, counting
// across zero-width joiners and non-joiners, which are not marks but do not
// end a run either.
func longestMarkRun(s string) int {
	longest, run := 0, 0
	for _, r := range s {
		switch {
		case isMark(r):
			run++
			longest = max(longest, run)
		case !isJoiner(r):
			run = 0
		}
	}
	return longest
}

// Joiners between combining marks must not reset the mark cap: the joiners
// are dropped afterwards, which would merge the runs on either side.
func TestCleanNameMarksAcrossJoiners(t *testing.T) {
	marks := func(n int) string { return strings.Repeat("\u0301", n) }
	for _, in := range []string{
		marks(12) + "\u200d\u200d" + marks(5) + "0",
		"a" + marks(16) + "\u200d\u200d" + marks(16),
		"a" + marks(16) + "\u200d" + marks(16) + "\u200d" + marks(16),
		"a" + marks(16) + "\u200c" + marks(16) + "b",
		"a" + marks(10) + "\u200d" + marks(10) + "b",
	} {
		out := cleanName(in)
		if n := longestMarkRun(out); n > maxMarkRun {
			t.Errorf("cleanName(%q) = %q has a run of %d marks", in, out, n)
		}
		if again := cleanName(out); again != out {
			t.Errorf("cleanName not idempotent: %q -> %q -> %q", in, out, again)
		}
	}
}

// Names with nothing a reader can see are treated as no name at all.
func TestCleanNameBlank(t *testing.T) {
	for _, in := range []string{
		"\u2800",              // braille blank
		"\u2800\u2800 \u2800", // braille blanks and a space
		"\u034f",              // combining grapheme joiner
		"\ufe0f",              // lone variation selector
		"\u180b",              // Mongolian variation selector
		"\u17b4\u17b5",        // Khmer inherent vowels
		"\u0301\u0301",        // marks with nothing to mark
		"\u3000\u2003",        // wide spaces
	} {
		if got := cleanName(in); got != "" {
			t.Errorf("cleanName(%q) = %q, want blank", in, got)
		}
	}
	for _, in := range []string{"\u2800Bob", "❤\ufe0f", "x\u034fy", "·", "1", "ᠠ\u180b"} {
		if got := cleanName(in); got != in {
			t.Errorf("cleanName(%q) = %q, want it unchanged", in, got)
		}
	}
	c := &ws.Client{ID: "c", Send: make(chan []byte, 1)}
	if got := applyName(c, "\u2800\u2800"); got != "Player" {
		t.Errorf("blank name applied as %q, want Player", got)
	}
}

// Anything the client's name field accepts (maxlength 16, counted in UTF-16
// code units) passes through unchanged apart from trimming.
func TestCleanNameAcceptsWhatTheClientAllows(t *testing.T) {
	for _, in := range []string{
		strings.Repeat("W", 16),
		strings.Repeat("😀", 8),
		strings.Repeat("語", 16),
		"👨\u200d👩\u200d👧\u200d👦abcde",
	} {
		if n := len(utf16.Encode([]rune(in))); n > 16 {
			t.Fatalf("test input %q is %d UTF-16 units", in, n)
		}
		if got := cleanName(in); got != in {
			t.Errorf("cleanName(%q) = %q", in, got)
		}
	}
}

func FuzzCleanName(f *testing.F) {
	for _, s := range []string{"Sam", "👨\u200d👩\u200d👧", "a\u200d", "\u200b   x", "🇳🇬🇳", "e\u0301\u0301\u0301", "\xff\xfe", "\u2800", "a" + strings.Repeat("\u0301", 70),
		strings.Repeat("\u0301", 12) + "\u200d\u200d" + strings.Repeat("\u0301", 5) + "0",
		"a" + strings.Repeat("\u0301", 16) + "\u200d" + strings.Repeat("\u0301", 16) + "\u200d" + strings.Repeat("\u0301", 16)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := cleanName(in)
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8: %q", out)
		}
		if n := uniseg.GraphemeClusterCount(out); n > maxNameGraphemes {
			t.Fatalf("%d characters: %q", n, out)
		}
		if len(out) > maxNameBytes {
			t.Fatalf("%d bytes: %q", len(out), out)
		}
		if out != strings.TrimSpace(out) {
			t.Fatalf("untrimmed: %q", out)
		}
		rs := []rune(out)
		for i, r := range rs {
			if isJoiner(r) {
				if i == 0 || i == len(rs)-1 || isJoiner(rs[i-1]) || isJoiner(rs[i+1]) || unicode.IsSpace(rs[i-1]) || unicode.IsSpace(rs[i+1]) {
					t.Fatalf("stray joiner at %d: %q", i, out)
				}
				continue
			}
			if dropRune(r) {
				t.Fatalf("kept %U: %q", r, out)
			}
		}
		if out != "" && !hasVisible(out) {
			t.Fatalf("nothing visible: %q", out)
		}
		if n := longestMarkRun(out); n > maxMarkRun {
			t.Fatalf("run of %d marks: %q", n, out)
		}
		if again := cleanName(out); again != out {
			t.Fatalf("not idempotent: %q -> %q", out, again)
		}
	})
}

func TestHostileNameIsCleanedBeforeBroadcast(t *testing.T) {
	h := newHarness(t)
	a, _ := h.connect()
	b, _ := h.connect()
	h.send(a, "join_queue", joinQueuePayload{Name: strings.Repeat("A", 500) + "\nFORGED"})
	h.send(b, "join_queue", joinQueuePayload{Name: "Bob"})
	var start gameStartPayload
	h.read(b, "game_start", &start)
	if start.Opponent.Name != strings.Repeat("A", 16) {
		t.Fatalf("opponent name %q was not cleaned", start.Opponent.Name)
	}
	h.send(a, "join_queue", joinQueuePayload{Name: " \n\t "})
}

func TestBlankQueueNameRejected(t *testing.T) {
	h := newHarness(t)
	a, _ := h.connect()
	h.send(a, "join_queue", joinQueuePayload{Name: "\u200b \n"})
	var e errorPayload
	h.read(a, "error", &e)
	if e.Code != "INVALID_PAYLOAD" || h.manager.QueueSize() != 0 {
		t.Fatalf("blank name accepted: %+v", e)
	}
}

// A player repeating join_queue while another player's goroutine matches
// them must not race on the name, and must not end up queued again while
// already in the new room.
func TestRequeueWhileBeingMatched(t *testing.T) {
	h := newHarness(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		a, aID := h.connect()
		b, _ := h.connect()
		h.send(a, "join_queue", joinQueuePayload{Name: "Alice"})
		h.read(a, "queue_status", nil)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				a.WriteJSON(map[string]any{"type": "join_queue", "payload": joinQueuePayload{Name: "Renamed"}})
			}
		}()
		h.send(b, "join_queue", joinQueuePayload{Name: "Bob"})
		h.read(b, "game_start", nil)
		wg.Wait()
		h.send(a, "ping", pingPayload{}) // processed after every join_queue
		h.read(a, "pong", nil)
		if h.manager.queue.Contains(aID) {
			t.Fatal("player queued again while in a match")
		}
		a.Close()
		b.Close()
		eventually(t, "clients did not disconnect", func() bool { return h.hub.ClientCount() == 0 })
	}
}
