package session

import (
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/mubbie/chaos-pong/backend/internal/game"
	"github.com/mubbie/chaos-pong/backend/internal/matchmaking"
	"github.com/mubbie/chaos-pong/backend/internal/tournament"
	"github.com/mubbie/chaos-pong/backend/internal/ws"
	"github.com/rivo/uniseg"
)

// Manager tracks all active game rooms and coordinates lifecycle.
type Manager struct {
	rooms map[string]*game.GameRoom
	mu    sync.RWMutex
	hub   *ws.Hub
	queue *matchmaking.Queue

	tauntCooldowns map[string]time.Time
	tauntMu        sync.Mutex

	rematches map[string]*rematchState
	rematchMu sync.Mutex

	spectators                 map[string][]*ws.Client // roomID → spectator clients
	specMu                     sync.RWMutex
	spectatorReactionCooldowns map[string]time.Time

	tournamentMgr *tournament.Manager

	privateLobbies map[string]*PrivateLobby // code → lobby
	privateMu      sync.Mutex

	// lobbyMu serializes everything that moves a player between the queue,
	// lobbies, tournaments and rooms, plus disconnect cleanup. Without it a
	// player could be matched while a second join_queue re-enqueued them,
	// or a match could start with a client whose connection had just ended.
	lobbyMu sync.Mutex

	// testHook, when set, is called at named points where concurrent
	// requests used to interleave badly, so tests can widen those windows.
	testHook func(point string)

	// health is the state of the liveness probe behind Healthy, and
	// healthCacheTTL how long one result is reused.
	health         liveness
	healthCacheTTL time.Duration
}

func (m *Manager) hook(point string) {
	if m.testHook != nil {
		m.testHook(point)
	}
}

// lobbyMessages change which queue, lobby, tournament or room a player is in.
var lobbyMessages = map[string]bool{
	"join_queue":          true,
	"leave_queue":         true,
	"rematch_request":     true,
	"spectate_match":      true,
	"leave_spectate":      true,
	"create_tournament":   true,
	"join_tournament":     true,
	"start_tournament":    true,
	"continue_tournament": true,
	"leave_tournament":    true,
	"leave_match":         true,
	"create_private":      true,
	"join_private":        true,
	"leave_private":       true,
}

// Display names are capped at 16 characters as a reader sees them (grapheme
// clusters, so a flag or a joined emoji counts once and is never cut in
// half) and at 128 bytes, which bounds a name made of long joined emoji.
// Anything the client's name field accepts (maxlength 16, counted in UTF-16
// code units, so at most 48 bytes) fits within both.
const (
	maxNameGraphemes = 16
	maxNameBytes     = 128
	// maxMarkRun caps a run of combining marks on one character. Real text
	// stacks a few; dozens ("zalgo" text) spill over neighbouring lines.
	// The client field allows at most 15 after one base character.
	maxMarkRun = 16
)

const (
	zwnj = '\u200c' // zero-width non-joiner
	zwj  = '\u200d' // zero-width joiner
)

func isJoiner(r rune) bool { return r == zwj || r == zwnj }

// dropRune reports whether r is removed from names: control characters,
// line and paragraph separators, and invisible formatting characters (bidi
// overrides, zero-width spaces, tag characters) apart from the joiners,
// plus the Hangul fillers that render as blank.
func dropRune(r rune) bool {
	switch {
	case r == utf8.RuneError, unicode.IsControl(r), unicode.In(r, unicode.Zl, unicode.Zp):
		return true
	case unicode.Is(unicode.Cf, r):
		return !isJoiner(r)
	}
	switch r {
	case '\u115f', '\u1160', '\u3164', '\uffa0':
		return true
	}
	return false
}

func isMark(r rune) bool { return unicode.In(r, unicode.Mn, unicode.Me) }

// isVisible reports whether r shows up on its own: a letter, digit,
// punctuation or symbol that is not one of the characters that render as
// blank (Hangul fillers, the Khmer inherent vowels, the braille blank).
func isVisible(r rune) bool {
	return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) &&
		!unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) && r != '\u2800'
}

func hasVisible(s string) bool {
	return strings.IndexFunc(s, isVisible) >= 0
}

// cleanName trims a display name, drops characters that could forge log
// lines, reorder text or hide it, and caps its length. Names are echoed to
// other players and included in every game_state frame. A name with
// nothing visible left in it comes back empty.
func cleanName(name string) string {
	var kept []rune
	marks := 0
	for _, r := range name {
		if dropRune(r) {
			continue
		}
		// Joiners do not end a run of marks: they can sit between marks
		// and are dropped below when nothing visible surrounds them, which
		// would join the runs on either side.
		if isMark(r) {
			if marks++; marks > maxMarkRun {
				continue
			}
		} else if !isJoiner(r) {
			marks = 0
		}
		kept = append(kept, r)
	}
	// A zero-width joiner or non-joiner only means something between two
	// visible characters (emoji sequences, Persian and Indic scripts).
	visible := func(i int) bool {
		return i >= 0 && i < len(kept) && !isJoiner(kept[i]) && !unicode.IsSpace(kept[i])
	}
	var b strings.Builder
	for i, r := range kept {
		if isJoiner(r) && (!visible(i-1) || !visible(i+1)) {
			continue
		}
		b.WriteRune(r)
	}

	trimmed := strings.TrimSpace(b.String())
	rest, end, state := trimmed, 0, -1
	for n := 0; n < maxNameGraphemes && rest != ""; n++ {
		var cluster string
		cluster, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
		if end+len(cluster) > maxNameBytes {
			if end == 0 {
				// The first character alone is over the cap (a long
				// joined emoji sequence or jamo run): cut it between
				// code points rather than return nothing.
				for _, r := range cluster {
					if end+utf8.RuneLen(r) > maxNameBytes {
						break
					}
					end += utf8.RuneLen(r)
				}
			}
			break
		}
		end += len(cluster)
	}
	cut := strings.TrimRightFunc(trimmed[:end], func(r rune) bool { return unicode.IsSpace(r) || isJoiner(r) })
	if !hasVisible(cut) {
		return ""
	}
	return cut
}

// applyName sets the client's name from a request, keeping its current
// name (or "Player") when the request has no usable one.
func applyName(c *ws.Client, requested string) string {
	name := cleanName(requested)
	if name == "" {
		name = c.GetName()
	}
	if name == "" {
		name = "Player"
	}
	c.SetName(name)
	return name
}

// NewManager creates a Manager wired to the Hub and Queue.
func NewManager(hub *ws.Hub, queue *matchmaking.Queue) *Manager {
	return &Manager{
		rooms:                      make(map[string]*game.GameRoom),
		hub:                        hub,
		queue:                      queue,
		tauntCooldowns:             make(map[string]time.Time),
		rematches:                  make(map[string]*rematchState),
		spectators:                 make(map[string][]*ws.Client),
		spectatorReactionCooldowns: make(map[string]time.Time),
		tournamentMgr:              tournament.NewManager(),
		privateLobbies:             make(map[string]*PrivateLobby),
		healthCacheTTL:             time.Second,
	}
}

// --- Message payloads ---

type joinQueuePayload struct {
	Name string `json:"name"`
}

type playerInputPayload struct {
	Direction int `json:"direction"`
}

type queueStatusPayload struct {
	Status         string `json:"status"`
	Position       int    `json:"position"`
	PlayersInQueue int    `json:"playersInQueue"`
}

type gameStartPayload struct {
	RoomID      string     `json:"roomId"`
	You         playerInfo `json:"you"`
	Opponent    playerInfo `json:"opponent"`
	Arena       arenaInfo  `json:"arena"`
	Countdown   int        `json:"countdown"`
	IsSpectator bool       `json:"isSpectator,omitempty"`
	ScoreToWin  int        `json:"scoreToWin,omitempty"`
}

type playerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Side string `json:"side"`
}

type arenaInfo struct {
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type scoreUpdatePayload struct {
	ScorerID     string `json:"scorerId"`
	ScorerName   string `json:"scorerName"`
	Player1Score int    `json:"player1Score"`
	Player2Score int    `json:"player2Score"`
}

type gameEndPayload struct {
	WinnerID    string           `json:"winnerId"`
	WinnerName  string           `json:"winnerName"`
	FinalScore  finalScore       `json:"finalScore"`
	RoomID      string           `json:"roomId"`
	Stats       *game.MatchStats `json:"stats,omitempty"`
	IsSpectator bool             `json:"isSpectator,omitempty"`
	IsForfeit   bool             `json:"isForfeit,omitempty"`
	// LeaverName is set for spectators of a forfeited match: the player
	// who left. IsForfeit is only sent to the player who won by it.
	LeaverName string `json:"leaverName,omitempty"`
}

type finalScore struct {
	Player1 int `json:"player1"`
	Player2 int `json:"player2"`
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type pingPayload struct {
	ClientTime int64 `json:"clientTime"`
}

type pongPayload struct {
	ClientTime int64 `json:"clientTime"`
	ServerTime int64 `json:"serverTime"`
}

type tauntPayload struct {
	TauntID int `json:"tauntId"`
}

type tauntBroadcastPayload struct {
	PlayerID string `json:"playerId"`
	TauntID  int    `json:"tauntId"`
}

type rematchState struct {
	RoomID     string
	Player1ID  string
	Player2ID  string
	P1Name     string
	P2Name     string
	ScoreToWin int
	Requests   map[string]bool
	Timer      *time.Timer
}

type rematchRequestPayload struct {
	RoomID string `json:"roomId"`
}

type rematchStatusPayload struct {
	Status string `json:"status"`
	RoomID string `json:"roomId"`
}

type matchInfo struct {
	RoomID         string `json:"roomId"`
	Player1Name    string `json:"player1Name"`
	Player2Name    string `json:"player2Name"`
	P1Score        int    `json:"p1Score"`
	P2Score        int    `json:"p2Score"`
	SpectatorCount int    `json:"spectatorCount"`
}

type matchListPayload struct {
	Matches []matchInfo `json:"matches"`
}

type spectateMatchPayload struct {
	RoomID string `json:"roomId"`
}

type spectatorReactionPayload struct {
	ReactionID int `json:"reactionId"`
}

type spectatorReactionBroadcast struct {
	SpectatorName string `json:"spectatorName"`
	ReactionID    int    `json:"reactionId"`
}

// --- Tournament payloads ---

type createTournamentPayload struct {
	Name string `json:"name"`
}

type joinTournamentPayload struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type tournamentCreatedPayload struct {
	Code string `json:"code"`
}

type participantInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type bracketMatchInfo struct {
	Player1  *participantInfo `json:"player1,omitempty"`
	Player2  *participantInfo `json:"player2,omitempty"`
	WinnerID string           `json:"winnerId,omitempty"`
	P1Score  int              `json:"p1Score,omitempty"`
	P2Score  int              `json:"p2Score,omitempty"`
}

type tournamentStatePayload struct {
	Code               string            `json:"code"`
	State              int               `json:"state"`
	Participants       []participantInfo `json:"participants"`
	HostID             string            `json:"hostId"`
	SemiFinal1         *bracketMatchInfo `json:"semiFinal1,omitempty"`
	SemiFinal2         *bracketMatchInfo `json:"semiFinal2,omitempty"`
	Final              *bracketMatchInfo `json:"finalMatch,omitempty"`
	ChampionID         string            `json:"championId,omitempty"`
	ChampionName       string            `json:"championName,omitempty"`
	WaitingForContinue bool              `json:"waitingForContinue,omitempty"`
	ActiveRoomID       string            `json:"activeRoomId,omitempty"`
}

// --- Private Lobby payloads ---

type createPrivatePayload struct {
	Name       string `json:"name"`
	ScoreToWin int    `json:"scoreToWin"`
}

type joinPrivatePayload struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type privateLobbyCreatedPayload struct {
	Code       string `json:"code"`
	ScoreToWin int    `json:"scoreToWin"`
}

// PrivateLobby represents a waiting room for a 2-player private match.
type PrivateLobby struct {
	Code       string
	HostID     string
	HostName   string
	ScoreToWin int
	CreatedAt  time.Time
	Timer      *time.Timer
}

// RouteMessage implements ws.MessageRouter.
func (m *Manager) RouteMessage(client *ws.Client, envelope ws.Envelope) {
	if lobbyMessages[envelope.Type] {
		m.lobbyMu.Lock()
		defer m.lobbyMu.Unlock()
	}
	switch envelope.Type {
	case "join_queue":
		m.handleJoinQueue(client, envelope.Payload)
	case "leave_queue":
		m.handleLeaveQueue(client)
	case "player_input":
		m.handlePlayerInput(client, envelope.Payload)
	case "ping":
		m.handlePing(client, envelope.Payload)
	case "taunt":
		m.handleTaunt(client, envelope.Payload)
	case "rematch_request":
		m.handleRematchRequest(client, envelope.Payload)
	case "list_matches":
		m.handleListMatches(client)
	case "spectate_match":
		m.handleSpectateMatch(client, envelope.Payload)
	case "leave_spectate":
		m.handleLeaveSpectate(client)
	case "spectator_reaction":
		m.handleSpectatorReaction(client, envelope.Payload)
	case "create_tournament":
		m.handleCreateTournament(client, envelope.Payload)
	case "join_tournament":
		m.handleJoinTournament(client, envelope.Payload)
	case "start_tournament":
		m.handleStartTournament(client, envelope.Payload)
	case "continue_tournament":
		m.handleContinueTournament(client)
	case "leave_match":
		m.handleLeaveMatch(client)
	case "pause_game":
		m.handlePauseGame(client)
	case "leave_tournament":
		m.handleLeaveTournament(client)
	case "create_private":
		m.handleCreatePrivate(client, envelope.Payload)
	case "join_private":
		m.handleJoinPrivate(client, envelope.Payload)
	case "leave_private":
		m.handleLeavePrivate(client)
	default:
		client.SendMessage("error", errorPayload{
			Code:    "UNKNOWN_TYPE",
			Message: "Unknown message type.",
		})
	}
}

func (m *Manager) handleJoinQueue(client *ws.Client, payload json.RawMessage) {
	if client.GetTournamentID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_TOURNAMENT", Message: "Leave the tournament first."})
		return
	}
	// Reject if already in a game
	if client.GetRoomID() != "" {
		client.SendMessage("error", errorPayload{
			Code:    "ALREADY_IN_GAME",
			Message: "You are already in a game.",
		})
		return
	}

	var p joinQueuePayload
	if err := json.Unmarshal(payload, &p); err == nil {
		p.Name = cleanName(p.Name)
	}
	if p.Name == "" {
		client.SendMessage("error", errorPayload{
			Code:    "INVALID_PAYLOAD",
			Message: "Name is required to join the queue.",
		})
		return
	}

	if m.queue.Contains(client.ID) {
		client.SendMessage("error", errorPayload{
			Code:    "ALREADY_IN_QUEUE",
			Message: "You are already in the queue.",
		})
		return
	}
	client.SetName(p.Name)

	err := m.queue.Enqueue(matchmaking.QueueEntry{
		ClientID: client.ID,
		Name:     p.Name,
		JoinedAt: time.Now(),
	})
	if err != nil {
		client.SendMessage("error", errorPayload{
			Code:    "ALREADY_IN_QUEUE",
			Message: "You are already in the queue.",
		})
		return
	}

	log.Printf("[manager] %q (%s) joined queue. Queue size: %d", p.Name, client.ID, m.queue.Size())

	client.SendMessage("queue_status", queueStatusPayload{
		Status:         "waiting",
		Position:       m.queue.Size(),
		PlayersInQueue: m.queue.Size(),
	})

	m.matchQueued()
}

func (m *Manager) handleLeaveQueue(client *ws.Client) {
	m.queue.Dequeue(client.ID)
	log.Printf("[manager] %s left queue", client.ID)
	client.SendMessage("queue_status", queueStatusPayload{
		Status: "left",
	})
}

func (m *Manager) handlePlayerInput(client *ws.Client, payload json.RawMessage) {
	roomID := client.GetRoomID()
	if roomID == "" {
		return // Silently ignore input when not in a game
	}

	var p playerInputPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}

	// Clamp direction to -1, 0, 1
	dir := game.PaddleDirection(p.Direction)
	if dir < -1 {
		dir = -1
	}
	if dir > 1 {
		dir = 1
	}

	if room := m.GetRoom(roomID); room != nil {
		room.SetInput(client.ID, dir)
	}
}

func (m *Manager) handlePing(client *ws.Client, payload json.RawMessage) {
	var p pingPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}
	client.SendMessage("pong", pongPayload{
		ClientTime: p.ClientTime,
		ServerTime: time.Now().UnixMilli(),
	})
}

func (m *Manager) handleTaunt(client *ws.Client, payload json.RawMessage) {
	roomID := client.GetRoomID()
	if roomID == "" {
		return // Not in a game
	}

	var p tauntPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}

	// Validate taunt ID (1-6)
	if p.TauntID < 1 || p.TauntID > 6 {
		return
	}

	// Rate limit: 2 second cooldown per player
	if !m.cooldownOver(m.tauntCooldowns, client.ID, 2*time.Second) {
		return
	}

	// Look up the room to get both player IDs
	room := m.GetRoom(roomID)
	if room == nil {
		return
	}

	p1ID, p2ID := room.GetPlayerIDs()
	broadcast := tauntBroadcastPayload{
		PlayerID: client.ID,
		TauntID:  p.TauntID,
	}

	if c := m.hub.GetClient(p1ID); c != nil {
		c.SendMessage("taunt", broadcast)
	}
	if c := m.hub.GetClient(p2ID); c != nil {
		c.SendMessage("taunt", broadcast)
	}

	// Also send to spectators
	m.eachSpectator(roomID, func(spec *ws.Client) { spec.SendMessage("taunt", broadcast) })
}

func (m *Manager) handleRematchRequest(client *ws.Client, payload json.RawMessage) {
	var p rematchRequestPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}

	rs, result := m.requestRematch(p.RoomID, client.ID)
	switch result {
	case rematchUnknown:
		client.SendMessage("rematch_status", rematchStatusPayload{Status: "timeout", RoomID: p.RoomID})
		return
	case rematchIgnored:
		return
	case rematchWaiting:
		client.SendMessage("rematch_status", rematchStatusPayload{Status: "waiting", RoomID: p.RoomID})
		return
	}

	declined := func() {
		for _, id := range []string{rs.Player1ID, rs.Player2ID} {
			if c := m.hub.GetClient(id); c != nil {
				c.SendMessage("rematch_status", rematchStatusPayload{Status: "declined", RoomID: p.RoomID})
			}
		}
	}

	// Either player may have moved on (queued, spectating, opened a lobby)
	// after asking; starting the rematch would put them in two places.
	if !m.isFree(rs.Player1ID) || !m.isFree(rs.Player2ID) {
		declined()
		return
	}

	m.hook("rematch:before-start")

	// A player whose connection is ending is no longer returned here.
	c1, c2 := m.hub.GetClient(rs.Player1ID), m.hub.GetClient(rs.Player2ID)
	if c1 == nil || c2 == nil {
		declined()
		return
	}
	c1.SendMessage("rematch_status", rematchStatusPayload{Status: "accepted", RoomID: p.RoomID})
	c2.SendMessage("rematch_status", rematchStatusPayload{Status: "accepted", RoomID: p.RoomID})
	m.startRoom(c1, c2, rs.P1Name, rs.P2Name, rs.ScoreToWin)
}

// isFree reports whether a connected player is outside every queue,
// lobby, tournament and room.
func (m *Manager) isFree(clientID string) bool {
	c := m.hub.GetClient(clientID)
	return c != nil && c.GetRoomID() == "" && c.GetTournamentID() == "" && !m.queue.Contains(clientID)
}

func (m *Manager) handleListMatches(client *ws.Client) {
	rooms := m.roomList()
	matches := make([]matchInfo, 0, len(rooms))
	for id, room := range rooms {
		p1Name, p2Name, p1Score, p2Score := room.GetMatchInfo()
		matches = append(matches, matchInfo{
			RoomID:         id,
			Player1Name:    p1Name,
			Player2Name:    p2Name,
			P1Score:        p1Score,
			P2Score:        p2Score,
			SpectatorCount: m.spectatorCount(id),
		})
	}
	client.SendMessage("match_list", matchListPayload{Matches: matches})
}

func (m *Manager) handleSpectateMatch(client *ws.Client, payload json.RawMessage) {
	var p spectateMatchPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}

	// Validate not already in a game or spectating
	if client.GetRoomID() != "" {
		client.SendMessage("error", errorPayload{
			Code:    "ALREADY_IN_GAME",
			Message: "Leave your current game first.",
		})
		return
	}

	// Validate room exists and is still being played. A room that finishes
	// after this check runs its end-of-match callback only once this
	// handler has released lobbyMu, so that callback will see the new
	// spectator and send it game_end after the game_start below.
	room := m.GetRoom(p.RoomID)
	if room == nil || room.IsOver() {
		client.SendMessage("error", errorPayload{
			Code:    "ROOM_NOT_FOUND",
			Message: "That match has ended.",
		})
		return
	}

	// Remove from queue if present
	m.queue.Dequeue(client.ID)

	m.addSpectator(p.RoomID, client)
	client.SetRoomID("spec:" + p.RoomID)

	m.hook("spectate:before-start")

	// Send game_start with spectator info
	p1Name, p2Name, p1Score, p2Score := room.GetMatchInfo()
	client.SendMessage("game_start", gameStartPayload{
		RoomID:      p.RoomID,
		You:         playerInfo{ID: client.ID, Name: client.GetName(), Side: "left"},
		Opponent:    playerInfo{ID: "", Name: "", Side: "right"},
		Arena:       arenaInfo{Width: game.ArenaWidth, Height: game.ArenaHeight},
		Countdown:   0,
		IsSpectator: true,
		ScoreToWin:  room.GetScoreToWin(),
	})

	// Also send a spectator_info message with current match context
	client.SendMessage("spectator_info", struct {
		Player1Name string `json:"player1Name"`
		Player2Name string `json:"player2Name"`
		P1Score     int    `json:"p1Score"`
		P2Score     int    `json:"p2Score"`
	}{
		Player1Name: p1Name,
		Player2Name: p2Name,
		P1Score:     p1Score,
		P2Score:     p2Score,
	})

	log.Printf("[manager] %s now spectating room %s", client.ID, p.RoomID)
}

func (m *Manager) handleLeaveSpectate(client *ws.Client) {
	roomID := client.GetRoomID()
	if roomID == "" || !strings.HasPrefix(roomID, "spec:") {
		return
	}
	actualRoomID := strings.TrimPrefix(roomID, "spec:")

	m.removeSpectator(actualRoomID, client.ID)

	client.SetRoomID("")
	log.Printf("[manager] %s left spectating room %s", client.ID, actualRoomID)
}

// stopSpectating takes a client off the spectator list of the match it is
// watching, if any, and clears its room. Callers hold lobbyMu.
func (m *Manager) stopSpectating(c *ws.Client) {
	if old := c.GetRoomID(); strings.HasPrefix(old, "spec:") {
		m.removeSpectator(strings.TrimPrefix(old, "spec:"), c.ID)
		c.ClearRoomID(old)
	}
}

func (m *Manager) handleSpectatorReaction(client *ws.Client, payload json.RawMessage) {
	roomID := client.GetRoomID()
	if roomID == "" || !strings.HasPrefix(roomID, "spec:") {
		return
	}
	actualRoomID := strings.TrimPrefix(roomID, "spec:")

	var p spectatorReactionPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return
	}

	// Validate reaction ID (1-6)
	if p.ReactionID < 1 || p.ReactionID > 6 {
		return
	}

	// Rate limit: 1 second cooldown
	if !m.cooldownOver(m.spectatorReactionCooldowns, client.ID, time.Second) {
		return
	}

	// Broadcast to all players + spectators in the room
	broadcast := spectatorReactionBroadcast{
		SpectatorName: client.GetName(),
		ReactionID:    p.ReactionID,
	}

	// Send to players
	if room := m.GetRoom(actualRoomID); room != nil {
		p1ID, p2ID := room.GetPlayerIDs()
		if c := m.hub.GetClient(p1ID); c != nil {
			c.SendMessage("spectator_reaction", broadcast)
		}
		if c := m.hub.GetClient(p2ID); c != nil {
			c.SendMessage("spectator_reaction", broadcast)
		}
	}

	// Send to all spectators
	m.eachSpectator(actualRoomID, func(spec *ws.Client) { spec.SendMessage("spectator_reaction", broadcast) })
}

func (m *Manager) createRoom(match *matchmaking.MatchResult) bool {
	return m.createRoomWithOptions(match, game.WinScore)
}

// createRoomWithOptions starts a match between two matched players. It
// returns false, and starts nothing, when either player's connection has
// ended; the caller decides what happens to the other one.
func (m *Manager) createRoomWithOptions(match *matchmaking.MatchResult, scoreToWin int) bool {
	c1 := m.hub.GetClient(match.Player1.ClientID)
	c2 := m.hub.GetClient(match.Player2.ClientID)
	if c1 == nil || c2 == nil {
		log.Printf("[manager] matched player disconnected before room creation")
		return false
	}
	m.startRoom(c1, c2, match.Player1.Name, match.Player2.Name, scoreToWin)
	return true
}

// --- Tournament handlers ---

func (m *Manager) handleCreateTournament(client *ws.Client, payload json.RawMessage) {
	// Validate not in game/queue/tournament
	if client.GetRoomID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_GAME", Message: "Leave your current game first."})
		return
	}
	if client.GetTournamentID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_TOURNAMENT", Message: "You are already in a tournament."})
		return
	}

	var p createTournamentPayload
	json.Unmarshal(payload, &p)
	name := applyName(client, p.Name)

	id := uuid.New().String()
	t := m.tournamentMgr.Create(id, client.ID)
	t.AddParticipant(client.ID, name)
	client.SetTournamentID(t.Code)

	// Remove from queue
	m.queue.Dequeue(client.ID)

	client.SendMessage("tournament_created", tournamentCreatedPayload{Code: t.Code})
	client.SendMessage("tournament_state", m.buildTournamentState(t))

	log.Printf("[tournament] %s created tournament %s (code: %s)", client.ID, id, t.Code)
}

func (m *Manager) handleJoinTournament(client *ws.Client, payload json.RawMessage) {
	var p joinTournamentPayload
	if err := json.Unmarshal(payload, &p); err != nil || p.Code == "" {
		client.SendMessage("error", errorPayload{Code: "INVALID_PAYLOAD", Message: "Tournament code is required."})
		return
	}

	if client.GetRoomID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_GAME", Message: "Leave your current game first."})
		return
	}
	if client.GetTournamentID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_TOURNAMENT", Message: "You are already in a tournament."})
		return
	}

	name := applyName(client, p.Name)

	t := m.tournamentMgr.Get(strings.ToUpper(p.Code))
	if t == nil {
		client.SendMessage("error", errorPayload{Code: "TOURNAMENT_NOT_FOUND", Message: "No tournament with that code."})
		return
	}

	if t.GetState() != tournament.StateLobby {
		client.SendMessage("error", errorPayload{Code: "TOURNAMENT_STARTED", Message: "Tournament has already started."})
		return
	}

	if !t.AddParticipant(client.ID, name) {
		client.SendMessage("error", errorPayload{Code: "TOURNAMENT_FULL", Message: "Tournament is full."})
		return
	}

	client.SetTournamentID(t.Code)

	// Remove from queue
	m.queue.Dequeue(client.ID)

	log.Printf("[tournament] %s joined tournament %s", client.ID, t.Code)

	// Broadcast updated state to all participants
	m.broadcastTournamentState(t)
}

func (m *Manager) handleStartTournament(client *ws.Client, _ json.RawMessage) {
	code := client.GetTournamentID()
	if code == "" {
		return
	}

	t := m.tournamentMgr.Get(code)
	if t == nil {
		return
	}

	if !t.IsHost(client.ID) {
		client.SendMessage("error", errorPayload{Code: "NOT_HOST", Message: "Only the host can start the tournament."})
		return
	}

	if !t.IsFull() {
		client.SendMessage("error", errorPayload{Code: "NOT_ENOUGH_PLAYERS", Message: "Need 4 players to start."})
		return
	}

	if !t.Start() {
		client.SendMessage("error", errorPayload{Code: "ALREADY_STARTED", Message: "Tournament has already started."})
		return
	}

	log.Printf("[tournament] %s started, waiting for host to continue", t.Code)

	// Wait for host to click Continue before starting first match
	t.SetWaitingForContinue(true)
	m.broadcastTournamentState(t)
}

func (m *Manager) handleContinueTournament(client *ws.Client) {
	code := client.GetTournamentID()
	if code == "" {
		return
	}

	t := m.tournamentMgr.Get(code)
	if t == nil {
		return
	}

	if !t.IsHost(client.ID) {
		client.SendMessage("error", errorPayload{Code: "NOT_HOST", Message: "Only the host can continue."})
		return
	}

	if !t.TryConsumeContinue() {
		return // Not waiting, or already consumed by another call
	}

	log.Printf("[tournament] %s host clicked continue, starting next match", t.Code)
	m.startTournamentMatch(t)
}

func (m *Manager) startTournamentMatch(t *tournament.Tournament) {
	p1, p2, ok := t.GetCurrentMatch()
	if !ok {
		return
	}

	c1 := m.hub.GetClient(p1.ClientID)
	c2 := m.hub.GetClient(p2.ClientID)
	if c1 == nil || c2 == nil {
		log.Printf("[tournament] player disconnected before match start in tournament %s", t.Code)
		// Forfeit: if one player missing, other wins
		if c1 != nil {
			t.RecordMatchResult(p1.ClientID, p1.Name, p2.ClientID, p2.Name, 1, 0)
		} else if c2 != nil {
			t.RecordMatchResult(p2.ClientID, p2.Name, p1.ClientID, p1.Name, 1, 0)
		} else {
			// Both gone, just advance
			t.RecordMatchResult(p1.ClientID, p1.Name, p2.ClientID, p2.Name, 0, 0)
		}
		if t.GetState() == tournament.StateComplete {
			m.completeTournament(t, " (pre-match forfeit)")
		} else {
			// Wait for host to click Continue
			t.SetWaitingForContinue(true)
			m.broadcastTournamentState(t)
		}
		return
	}

	m.createTournamentRoom(t, p1, p2, c1, c2)
}

func (m *Manager) createTournamentRoom(t *tournament.Tournament, p1, p2 tournament.Participant, c1, c2 *ws.Client) {
	roomID := uuid.New().String()
	t.SetActiveRoomID(roomID)

	log.Printf("[tournament] creating room %s for %q vs %q (tournament %s)", roomID, p1.Name, p2.Name, t.Code)

	// Waiting tournament players watch as spectators.
	broadcast := m.roomBroadcast(roomID, c1, c2)

	onScore := func(scorerID, scorerName string, p1Score, p2Score int) {
		payload := scoreUpdatePayload{
			ScorerID:     scorerID,
			ScorerName:   scorerName,
			Player1Score: p1Score,
			Player2Score: p2Score,
		}
		c1.SendMessage("score_update", payload)
		c2.SendMessage("score_update", payload)
		m.eachSpectator(roomID, func(spec *ws.Client) { spec.SendMessage("score_update", payload) })
	}

	// Like the public onEnd, this takes lobbyMu so it cannot interleave
	// with a disconnect that reassigns the host or a player leaving.
	onEnd := func(endRoomID, winnerID, winnerName string, p1Score, p2Score int, stats game.MatchStats) {
		m.lobbyMu.Lock()
		defer m.lobbyMu.Unlock()

		if t.GetActiveRoomID() == endRoomID {
			t.SetActiveRoomID("")
		}
		if !m.finishRoom(endRoomID, []*ws.Client{c1, c2}, gameEndPayload{
			WinnerID:   winnerID,
			WinnerName: winnerName,
			FinalScore: finalScore{Player1: p1Score, Player2: p2Score},
			RoomID:     endRoomID,
			Stats:      &stats,
		}, true) {
			return // already finished by a forfeit or cancellation
		}

		// If tournament was cancelled/removed while match was in progress, skip tournament logic.
		// Players will return to lobby via normal game-end flow since their tournamentID was cleared.
		if m.tournamentMgr.Get(t.Code) != t {
			log.Printf("[tournament] match ended in room %s but tournament %s was already cancelled", endRoomID, t.Code)
			return
		}

		// Determine loser and record result
		var loserID, loserName string
		if winnerID == p1.ClientID {
			loserID, loserName = p2.ClientID, p2.Name
		} else {
			loserID, loserName = p1.ClientID, p1.Name
		}
		t.RecordMatchResult(winnerID, winnerName, loserID, loserName, p1Score, p2Score)

		if t.GetState() == tournament.StateComplete {
			m.completeTournament(t, "")
			return
		}

		// Wait for host to click Continue before starting next match
		t.SetWaitingForContinue(true)
		m.broadcastTournamentState(t)
	}

	room := game.NewGameRoom(
		roomID,
		game.PlayerInfo{ID: p1.ClientID, Name: p1.Name},
		game.PlayerInfo{ID: p2.ClientID, Name: p2.Name},
		broadcast,
		onScore,
		onEnd,
	)

	m.addRoom(roomID, room)

	// Waiting tournament players may watch other matches; the two about to
	// play must stop, or that match's end would tear down this one.
	m.stopSpectating(c1)
	m.stopSpectating(c2)
	c1.SetRoomID(roomID)
	c2.SetRoomID(roomID)

	// Send game_start to both players
	c1.SendMessage("game_start", gameStartPayload{
		RoomID:    roomID,
		You:       playerInfo{ID: c1.ID, Name: c1.GetName(), Side: "left"},
		Opponent:  playerInfo{ID: c2.ID, Name: c2.GetName(), Side: "right"},
		Arena:     arenaInfo{Width: game.ArenaWidth, Height: game.ArenaHeight},
		Countdown: 3,
	})
	c2.SendMessage("game_start", gameStartPayload{
		RoomID:    roomID,
		You:       playerInfo{ID: c2.ID, Name: c2.GetName(), Side: "right"},
		Opponent:  playerInfo{ID: c1.ID, Name: c1.GetName(), Side: "left"},
		Arena:     arenaInfo{Width: game.ArenaWidth, Height: game.ArenaHeight},
		Countdown: 3,
	})

	// Auto-spectate waiting players
	waitingIDs := t.GetWaitingPlayers()
	for _, wid := range waitingIDs {
		wc := m.hub.GetClient(wid)
		if wc == nil {
			continue
		}
		// A waiting player may be watching another match; stop that first,
		// or its end would pull them out of this one.
		m.stopSpectating(wc)
		m.addSpectator(roomID, wc)
		wc.SetRoomID("spec:" + roomID)

		p1Name, p2Name, p1Score, p2Score := room.GetMatchInfo()
		wc.SendMessage("game_start", gameStartPayload{
			RoomID:      roomID,
			You:         playerInfo{ID: wc.ID, Name: wc.GetName(), Side: "left"},
			Opponent:    playerInfo{ID: "", Name: "", Side: "right"},
			Arena:       arenaInfo{Width: game.ArenaWidth, Height: game.ArenaHeight},
			Countdown:   0,
			IsSpectator: true,
		})
		wc.SendMessage("spectator_info", struct {
			Player1Name string `json:"player1Name"`
			Player2Name string `json:"player2Name"`
			P1Score     int    `json:"p1Score"`
			P2Score     int    `json:"p2Score"`
		}{
			Player1Name: p1Name,
			Player2Name: p2Name,
			P1Score:     p1Score,
			P2Score:     p2Score,
		})
	}

	// Broadcast updated state so non-playing participants have activeRoomId
	// and waitingForContinue=false (needed for "Watch Match" button on bracket)
	m.broadcastTournamentState(t)

	go room.Run()
}

func (m *Manager) buildTournamentState(t *tournament.Tournament) tournamentStatePayload {
	// Take a consistent snapshot under one lock to prevent data races
	snap := t.Snapshot()

	participants := make([]participantInfo, 0, len(snap.Participants))
	for _, p := range snap.Participants {
		participants = append(participants, participantInfo{ID: p.ClientID, Name: p.Name})
	}

	payload := tournamentStatePayload{
		Code:               snap.Code,
		State:              int(snap.State),
		Participants:       participants,
		HostID:             snap.HostID,
		WaitingForContinue: snap.WaitingForContinue,
		ActiveRoomID:       snap.ActiveRoomID,
	}

	// Build bracket info from the snapshot
	if snap.State >= tournament.StateSemiFinal1 {
		payload.SemiFinal1 = &bracketMatchInfo{
			Player1: &participantInfo{ID: snap.Bracket.SemiFinal1[0].ClientID, Name: snap.Bracket.SemiFinal1[0].Name},
			Player2: &participantInfo{ID: snap.Bracket.SemiFinal1[1].ClientID, Name: snap.Bracket.SemiFinal1[1].Name},
		}
		if snap.Bracket.SF1Result != nil {
			payload.SemiFinal1.WinnerID = snap.Bracket.SF1Result.WinnerID
			payload.SemiFinal1.P1Score = snap.Bracket.SF1Result.P1Score
			payload.SemiFinal1.P2Score = snap.Bracket.SF1Result.P2Score
		}

		payload.SemiFinal2 = &bracketMatchInfo{
			Player1: &participantInfo{ID: snap.Bracket.SemiFinal2[0].ClientID, Name: snap.Bracket.SemiFinal2[0].Name},
			Player2: &participantInfo{ID: snap.Bracket.SemiFinal2[1].ClientID, Name: snap.Bracket.SemiFinal2[1].Name},
		}
		if snap.Bracket.SF2Result != nil {
			payload.SemiFinal2.WinnerID = snap.Bracket.SF2Result.WinnerID
			payload.SemiFinal2.P1Score = snap.Bracket.SF2Result.P1Score
			payload.SemiFinal2.P2Score = snap.Bracket.SF2Result.P2Score
		}
	}

	if snap.State >= tournament.StateFinal && snap.Bracket.FinalPair[0].ClientID != "" {
		payload.Final = &bracketMatchInfo{
			Player1: &participantInfo{ID: snap.Bracket.FinalPair[0].ClientID, Name: snap.Bracket.FinalPair[0].Name},
			Player2: &participantInfo{ID: snap.Bracket.FinalPair[1].ClientID, Name: snap.Bracket.FinalPair[1].Name},
		}
		if snap.Bracket.FinalResult != nil {
			payload.Final.WinnerID = snap.Bracket.FinalResult.WinnerID
			payload.Final.P1Score = snap.Bracket.FinalResult.P1Score
			payload.Final.P2Score = snap.Bracket.FinalResult.P2Score
		}
	}

	if snap.State == tournament.StateComplete {
		payload.ChampionID = snap.ChampionID
		payload.ChampionName = snap.ChampionName
	}

	return payload
}

func (m *Manager) broadcastTournamentState(t *tournament.Tournament) {
	state := m.buildTournamentState(t)
	// Use thread-safe copy of participants to avoid holding lock during I/O
	for _, p := range t.GetParticipantsCopy() {
		if c := m.hub.GetClient(p.ClientID); c != nil {
			c.SendMessage("tournament_state", state)
		}
	}
}

// handleLeaveTournament allows a player to voluntarily leave a tournament.
// In lobby state: normal leave/rejoin. After start: immediately cancels the
// entire tournament for everyone, force-stopping any active match.
func (m *Manager) handleLeaveTournament(client *ws.Client) {
	code := client.GetTournamentID()
	if code == "" {
		return
	}

	t := m.tournamentMgr.Get(code)
	if t == nil {
		client.SetTournamentID("")
		return
	}

	state := t.GetState()

	// --- After tournament has started: immediate cancel for everyone ---
	if state != tournament.StateLobby && state != tournament.StateComplete {
		log.Printf("[tournament] %s cancelled: %s left (state=%d)", code, client.ID, state)

		// End any active match first, so its players and spectators have
		// game_end and are out of the room before tournament_cancelled
		// tells them they can play again. A match that is still going is
		// stopped as a forfeit. One that has just ended on its own is
		// finished here with its real result; its end-of-match callback,
		// waiting for lobbyMu, then finds the room gone and does nothing.
		activeRoom := t.GetActiveRoomID()
		if room := m.GetRoom(activeRoom); activeRoom != "" && room != nil {
			t.SetActiveRoomID("")
			var players []*ws.Client
			p1ID, p2ID := room.GetPlayerIDs()
			for _, pid := range []string{p1ID, p2ID} {
				if pc := m.hub.GetClient(pid); pc != nil {
					players = append(players, pc)
				}
			}
			if room.Stop() {
				m.finishRoom(activeRoom, players, gameEndPayload{
					RoomID:    activeRoom,
					IsForfeit: true,
				}, false)
			} else if res, ok := room.Result(); ok {
				m.finishRoom(activeRoom, players, gameEndPayload{
					WinnerID:   res.WinnerID,
					WinnerName: res.WinnerName,
					FinalScore: finalScore{Player1: res.P1Score, Player2: res.P2Score},
					RoomID:     activeRoom,
					Stats:      &res.Stats,
				}, true)
			}
		}

		// Clear the leaving player's tournament ID
		client.SetTournamentID("")
		t.RemoveParticipant(client.ID)

		// Notify ALL remaining participants that the tournament is cancelled
		for _, p := range t.GetParticipantsCopy() {
			if c := m.hub.GetClient(p.ClientID); c != nil {
				c.ClearTournamentID(code)
				c.SendMessage("tournament_cancelled", map[string]string{
					"reason": "A player left the tournament.",
				})
			}
		}

		// The leaver too: a player who leaves from a match has only had
		// its game_end and is waiting for this to get back to the lobby.
		client.SendMessage("tournament_cancelled", map[string]string{
			"reason": "You left the tournament.",
		})

		m.tournamentMgr.RemoveTournament(t)
		log.Printf("[tournament] %s removed (player left)", code)
		return
	}

	// --- Lobby state or Complete state: normal leave ---
	wasHost := t.IsHost(client.ID)
	t.RemoveParticipant(client.ID)
	client.SetTournamentID("")

	if t.ParticipantCount() == 0 {
		m.tournamentMgr.RemoveTournament(t)
		log.Printf("[tournament] %s removed (empty after leave)", code)
	} else {
		if wasHost {
			t.ReassignHost(client.ID)
			log.Printf("[tournament] %s host reassigned after leave", code)
		}
		m.broadcastTournamentState(t)
	}

	log.Printf("[manager] %s left tournament %s", client.ID, code)
}

// handleTournamentMatchEnd handles tournament advancement after a match ends
// via forfeit (disconnect or leave_match), since Stop() bypasses the onEnd callback.
func (m *Manager) handleTournamentMatchEnd(tournCode, winnerID, winnerName, loserID, loserName string, p1Score, p2Score int) {
	t := m.tournamentMgr.Get(tournCode)
	if t == nil {
		return
	}

	// Only process if tournament is in a match state
	state := t.GetState()
	if state == tournament.StateLobby || state == tournament.StateComplete {
		return
	}

	t.RecordMatchResult(winnerID, winnerName, loserID, loserName, p1Score, p2Score)
	t.SetActiveRoomID("")

	if t.GetState() == tournament.StateComplete {
		m.completeTournament(t, " (forfeit)")
	} else {
		// Wait for host to click Continue (same as normal match end)
		t.SetWaitingForContinue(true)
		m.broadcastTournamentState(t)
	}
}

// clearTournamentIDs clears the TournamentID for all connected participants
// still in this tournament.
func (m *Manager) clearTournamentIDs(t *tournament.Tournament) {
	for _, p := range t.GetParticipantsCopy() {
		if c := m.hub.GetClient(p.ClientID); c != nil {
			c.ClearTournamentID(t.Code)
		}
	}
}

// HandleDisconnect handles a player disconnecting.
func (m *Manager) HandleDisconnect(clientID string) {
	m.lobbyMu.Lock()
	defer m.lobbyMu.Unlock()

	// Remove from queue if present
	m.queue.Dequeue(clientID)

	// Clean up taunt cooldown and spectator reaction cooldown
	m.forgetCooldowns(clientID)

	// Clean up any private lobby
	m.closePrivateLobbiesOf(clientID)

	// Clean up any pending rematch and tell the other player
	for _, rs := range m.cancelRematchesOf(clientID) {
		otherID := rs.Player1ID
		if otherID == clientID {
			otherID = rs.Player2ID
		}
		if c := m.hub.GetClient(otherID); c != nil {
			c.SendMessage("rematch_status", rematchStatusPayload{Status: "declined", RoomID: rs.RoomID})
		}
	}

	// Stop spectating
	m.removeSpectatorEverywhere(clientID)

	// Check if in a tournament
	tournCode := m.tournamentMgr.FindByPlayer(clientID)
	isTournament := false
	var loserName string
	if tournCode != "" {
		t := m.tournamentMgr.Get(tournCode)
		if t != nil {
			currentState := t.GetState()
			if currentState == tournament.StateLobby {
				// In lobby — remove participant and handle host reassignment
				wasHost := t.IsHost(clientID)
				t.RemoveParticipant(clientID)
				if t.ParticipantCount() == 0 {
					m.tournamentMgr.RemoveTournament(t)
					log.Printf("[tournament] %s removed (empty)", tournCode)
				} else {
					if wasHost {
						t.ReassignHost(clientID)
						log.Printf("[tournament] %s host reassigned after disconnect", tournCode)
					}
					m.broadcastTournamentState(t)
				}
			} else if currentState != tournament.StateComplete {
				// Tournament is in progress — flag for bracket advancement after forfeit
				isTournament = true
				loserName = t.GetParticipantName(clientID)

				// Disconnected participants stay in the bracket (they forfeit
				// their next match), so hand the host role to someone still
				// connected: only the host can start the next match.
				online := func(id string) bool { return id != clientID && m.hub.GetClient(id) != nil }
				if !t.HasParticipantWhere(online) {
					// Nobody left to play or watch: drop the tournament
					// rather than keeping it forever.
					m.tournamentMgr.RemoveTournament(t)
					log.Printf("[tournament] %s removed (all participants disconnected)", tournCode)
				} else {
					if t.IsHost(clientID) {
						t.ReassignHostTo(clientID, online)
						log.Printf("[tournament] %s host reassigned after disconnect", tournCode)
					}
					if t.IsWaitingForContinue() {
						m.broadcastTournamentState(t)
					}
				}
			}
		}
	}

	// Check if in a game room
	foundRoomID, foundRoom := m.roomWithPlayer(clientID)
	if foundRoom == nil {
		return
	}

	log.Printf("[manager] player %s disconnected from room %s (tournament=%v)", clientID, foundRoomID, isTournament)

	// Stop the game and declare the other player the winner
	foundRoom.Stop()

	winnerID, winnerName, p1Score, p2Score, stats, alreadyFinished := foundRoom.GetForfeitResult(clientID)

	if alreadyFinished {
		// The room's end-of-match callback is waiting for lobbyMu and will
		// clean up; it sees this client as gone and offers no rematch.
		log.Printf("[manager] room %s was already finished, skipping forfeit logic", foundRoomID)
		return
	}

	var players []*ws.Client
	if winner := m.hub.GetClient(winnerID); winner != nil {
		players = append(players, winner)
	}
	m.finishRoom(foundRoomID, players, gameEndPayload{
		WinnerID:   winnerID,
		WinnerName: winnerName,
		FinalScore: finalScore{Player1: p1Score, Player2: p2Score},
		RoomID:     foundRoomID,
		Stats:      &stats,
		IsForfeit:  true,
	}, false)

	if isTournament {
		// Tournament match: advance bracket (onEnd was bypassed by Stop())
		m.handleTournamentMatchEnd(tournCode, winnerID, winnerName, clientID, loserName, p1Score, p2Score)
	}
}

// handleLeaveMatch allows a player to voluntarily forfeit and leave a match.
func (m *Manager) handleLeaveMatch(client *ws.Client) {
	clientID := client.ID

	// Find the room this player is in
	foundRoomID, foundRoom := m.roomWithPlayer(clientID)
	if foundRoom == nil {
		return
	}

	// Check if this is a tournament match
	tournCode := client.GetTournamentID()
	isTournament := false
	if tournCode != "" {
		if t := m.tournamentMgr.Get(tournCode); t != nil && t.GetState() != tournament.StateLobby {
			isTournament = true
		}
	}

	log.Printf("[manager] player %s voluntarily left room %s (tournament=%v)", clientID, foundRoomID, isTournament)

	// Stop the game and declare the other player the winner
	foundRoom.Stop()

	winnerID, winnerName, p1Score, p2Score, stats, alreadyFinished := foundRoom.GetForfeitResult(clientID)

	if alreadyFinished {
		log.Printf("[manager] room %s was already finished, skipping leave match forfeit logic", foundRoomID)
		return
	}

	// Clear the leaving player's room and notify the remaining player
	client.ClearRoomID(foundRoomID)
	var players []*ws.Client
	if winner := m.hub.GetClient(winnerID); winner != nil {
		players = append(players, winner)
	}
	m.finishRoom(foundRoomID, players, gameEndPayload{
		WinnerID:   winnerID,
		WinnerName: winnerName,
		FinalScore: finalScore{Player1: p1Score, Player2: p2Score},
		RoomID:     foundRoomID,
		Stats:      &stats,
		IsForfeit:  true,
	}, false)

	if isTournament {
		// Tournament match: advance bracket (onEnd was bypassed by Stop())
		m.handleTournamentMatchEnd(tournCode, winnerID, winnerName, clientID, client.GetName(), p1Score, p2Score)
	} else {
		m.cancelRematch(foundRoomID)
	}
}

// handlePauseGame toggles the pause state for a game room.
// Either player can pause or unpause. Spectators cannot pause.
func (m *Manager) handlePauseGame(client *ws.Client) {
	if _, room := m.roomWithPlayer(client.ID); room != nil {
		room.TogglePause(client.ID)
	}
}

// --- Private lobby handlers ---

func (m *Manager) handleCreatePrivate(client *ws.Client, payload json.RawMessage) {
	// Validate not already in a game or private lobby
	if client.GetRoomID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_GAME", Message: "Leave your current game first."})
		return
	}
	if client.GetTournamentID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_TOURNAMENT", Message: "Leave the tournament first."})
		return
	}

	var p createPrivatePayload
	json.Unmarshal(payload, &p)
	name := applyName(client, p.Name)

	scoreToWin := p.ScoreToWin
	if scoreToWin != 5 && scoreToWin != 7 && scoreToWin != 11 {
		scoreToWin = game.WinScore // default
	}

	// Remove from queue if present
	m.queue.Dequeue(client.ID)

	lobby := m.openPrivateLobby(client.ID, name, scoreToWin)
	client.SetRoomID("private:" + lobby.Code)

	client.SendMessage("private_lobby_created", privateLobbyCreatedPayload{
		Code:       lobby.Code,
		ScoreToWin: scoreToWin,
	})

	log.Printf("[private] %s created lobby %s (scoreToWin=%d)", client.ID, lobby.Code, scoreToWin)
}

func (m *Manager) handleJoinPrivate(client *ws.Client, payload json.RawMessage) {
	var p joinPrivatePayload
	if err := json.Unmarshal(payload, &p); err != nil || p.Code == "" {
		client.SendMessage("error", errorPayload{Code: "INVALID_PAYLOAD", Message: "Lobby code is required."})
		return
	}

	if client.GetRoomID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_GAME", Message: "Leave your current game first."})
		return
	}
	if client.GetTournamentID() != "" {
		client.SendMessage("error", errorPayload{Code: "ALREADY_IN_TOURNAMENT", Message: "Leave the tournament first."})
		return
	}

	name := applyName(client, p.Name)

	code := strings.ToUpper(p.Code)

	lobby, errCode := m.claimPrivateLobby(code, client.ID)
	switch errCode {
	case "LOBBY_NOT_FOUND":
		client.SendMessage("error", errorPayload{Code: errCode, Message: "No lobby with that code."})
		return
	case "SELF_JOIN":
		client.SendMessage("error", errorPayload{Code: errCode, Message: "You can't join your own lobby."})
		return
	}

	// Clear the host's lobby room ID
	if c := m.hub.GetClient(lobby.HostID); c != nil {
		c.ClearRoomID("private:" + code)
	}

	// Remove joiner from queue
	m.queue.Dequeue(client.ID)

	log.Printf("[private] %s joined lobby %s (host: %s, scoreToWin=%d)", client.ID, code, lobby.HostID, lobby.ScoreToWin)

	// Create room with custom scoreToWin
	if !m.createRoomWithOptions(&matchmaking.MatchResult{
		Player1: matchmaking.QueueEntry{ClientID: lobby.HostID, Name: lobby.HostName, JoinedAt: time.Now()},
		Player2: matchmaking.QueueEntry{ClientID: client.ID, Name: name, JoinedAt: time.Now()},
	}, lobby.ScoreToWin) {
		// The host's connection ended as we joined.
		client.SendMessage("error", errorPayload{Code: "LOBBY_NOT_FOUND", Message: "That lobby is no longer open."})
	}
}

func (m *Manager) handleLeavePrivate(client *ws.Client) {
	roomID := client.GetRoomID()
	if !strings.HasPrefix(roomID, "private:") {
		return
	}
	code := strings.TrimPrefix(roomID, "private:")

	m.closePrivateLobby(code)

	client.SetRoomID("")
	log.Printf("[private] %s left/cancelled lobby %s", client.ID, code)
}

// GetRoom returns a room by ID, or nil.
func (m *Manager) GetRoom(roomID string) *game.GameRoom {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rooms[roomID]
}

// ActiveRoomCount returns the number of in-progress games.
func (m *Manager) ActiveRoomCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.rooms)
}

// ClientCount returns the number of connected WebSocket clients.
func (m *Manager) ClientCount() int {
	return m.hub.ClientCount()
}

// QueueSize returns the number of players waiting in the matchmaking queue.
func (m *Manager) QueueSize() int {
	return m.queue.Size()
}

// matchQueued starts matches from the queue while it holds a pair. When a
// matched player's connection has just ended, the other player goes back in
// the queue and matching is tried again.
func (m *Manager) matchQueued() {
	for {
		match, found := m.queue.TryMatch()
		if !found {
			return
		}
		if m.createRoom(match) {
			continue
		}
		for _, p := range []matchmaking.QueueEntry{match.Player1, match.Player2} {
			c := m.hub.GetClient(p.ClientID)
			if c == nil || m.queue.Enqueue(p) != nil {
				continue
			}
			c.SendMessage("queue_status", queueStatusPayload{
				Status:         "waiting",
				Position:       m.queue.Size(),
				PlayersInQueue: m.queue.Size(),
			})
		}
	}
}

// roomBroadcast returns the function a room calls with each new state, to
// send it to the room's players and spectators. The room sends a frame
// after releasing its lock, by which time a player may have left and
// joined another match, so it only goes to clients still in this room.
func (m *Manager) roomBroadcast(roomID string, c1, c2 *ws.Client) func(game.GameState) {
	return func(state game.GameState) {
		data, err := ws.MarshalEnvelope("game_state", state)
		if err != nil {
			return
		}
		c1.SendRawInRoom(roomID, data)
		c2.SendRawInRoom(roomID, data)
		m.eachSpectator(roomID, func(spec *ws.Client) { spec.SendRawInRoom("spec:"+roomID, data) })
	}
}

// startRoom creates and runs a public or private match between two
// connected players. Callers hold lobbyMu.
func (m *Manager) startRoom(c1, c2 *ws.Client, name1, name2 string, scoreToWin int) {
	roomID := uuid.New().String()

	log.Printf("[manager] creating room %s: %q vs %q (scoreToWin=%d)", roomID, name1, name2, scoreToWin)

	broadcast := m.roomBroadcast(roomID, c1, c2)

	// Score callback
	onScore := func(scorerID, scorerName string, p1Score, p2Score int) {
		payload := scoreUpdatePayload{
			ScorerID:     scorerID,
			ScorerName:   scorerName,
			Player1Score: p1Score,
			Player2Score: p2Score,
		}
		c1.SendMessage("score_update", payload)
		c2.SendMessage("score_update", payload)
		m.eachSpectator(roomID, func(spec *ws.Client) { spec.SendMessage("score_update", payload) })
	}

	// Game end callback. It runs on the room's goroutine after the room
	// lock is released, and takes lobbyMu like every other change to who is
	// where, so a spectate, queue or disconnect request is handled either
	// entirely before it or entirely after it.
	onEnd := func(roomID, winnerID, winnerName string, p1Score, p2Score int, stats game.MatchStats) {
		m.lobbyMu.Lock()
		defer m.lobbyMu.Unlock()

		if !m.finishRoom(roomID, []*ws.Client{c1, c2}, gameEndPayload{
			WinnerID:   winnerID,
			WinnerName: winnerName,
			FinalScore: finalScore{Player1: p1Score, Player2: p2Score},
			RoomID:     roomID,
			Stats:      &stats,
		}, true) {
			return // already finished by a forfeit
		}
		m.hook("end:notified")

		// Offer a rematch only to players who are still connected: a
		// disconnect that was handled while the room was finishing has
		// already cleaned up after this player.
		if m.hub.GetClient(c1.ID) == nil || m.hub.GetClient(c2.ID) == nil {
			return
		}
		m.offerRematch(&rematchState{
			RoomID:     roomID,
			Player1ID:  c1.ID,
			Player2ID:  c2.ID,
			P1Name:     name1,
			P2Name:     name2,
			ScoreToWin: scoreToWin,
			Requests:   make(map[string]bool),
		})
	}

	room := game.NewGameRoom(
		roomID,
		game.PlayerInfo{ID: c1.ID, Name: name1},
		game.PlayerInfo{ID: c2.ID, Name: name2},
		broadcast,
		onScore,
		onEnd,
		game.WithScoreToWin(scoreToWin),
	)

	m.addRoom(roomID, room)

	// The queue, private lobbies and rematches only take players who are
	// not watching a match, but a player must never be left on a
	// spectator list once they are playing.
	m.stopSpectating(c1)
	m.stopSpectating(c2)
	c1.SetRoomID(roomID)
	c2.SetRoomID(roomID)

	// Send game_start to both players
	c1.SendMessage("game_start", gameStartPayload{
		RoomID:     roomID,
		You:        playerInfo{ID: c1.ID, Name: c1.GetName(), Side: "left"},
		Opponent:   playerInfo{ID: c2.ID, Name: c2.GetName(), Side: "right"},
		Arena:      arenaInfo{Width: game.ArenaWidth, Height: game.ArenaHeight},
		Countdown:  3,
		ScoreToWin: scoreToWin,
	})
	c2.SendMessage("game_start", gameStartPayload{
		RoomID:     roomID,
		You:        playerInfo{ID: c2.ID, Name: c2.GetName(), Side: "right"},
		Opponent:   playerInfo{ID: c1.ID, Name: c1.GetName(), Side: "left"},
		Arena:      arenaInfo{Width: game.ArenaWidth, Height: game.ArenaHeight},
		Countdown:  3,
		ScoreToWin: scoreToWin,
	})

	// Start the game loop
	go room.Run()
}

// finishRoom removes a finished room and frees its players and spectators
// before telling them the result, so a request they send in reply (such as
// join_queue) is not refused as coming from someone still in a game.
// players receive payload; spectators receive a copy marked IsSpectator,
// with the match stats when withStats is set. For a forfeit, spectators are
// told who left instead of being sent IsForfeit, which means "you won
// because your opponent left". Callers hold lobbyMu.
//
// Only the first call for a room does anything; it reports whether this
// call was that one, so a forfeit and the room's own end-of-match callback
// never both report the end.
func (m *Manager) finishRoom(roomID string, players []*ws.Client, payload gameEndPayload, withStats bool) bool {
	room := m.takeRoom(roomID)
	if room == nil {
		return false
	}
	for _, c := range players {
		c.ClearRoomID(roomID)
	}
	specs := m.takeSpectators(roomID)
	for _, s := range specs {
		s.ClearRoomID("spec:" + roomID)
	}
	log.Printf("[manager] room %s removed", roomID)

	for _, c := range players {
		c.SendMessage("game_end", payload)
	}
	specPayload := payload
	specPayload.IsSpectator = true
	specPayload.IsForfeit = false
	if payload.IsForfeit && payload.WinnerID != "" {
		p1ID, _ := room.GetPlayerIDs()
		p1Name, p2Name, _, _ := room.GetMatchInfo()
		specPayload.LeaverName = p1Name
		if payload.WinnerID == p1ID {
			specPayload.LeaverName = p2Name
		}
	}
	if !withStats {
		specPayload.Stats = nil
	}
	for _, s := range specs {
		s.SendMessage("game_end", specPayload)
	}
	return true
}

// completeTournament frees the participants of a finished tournament, then
// sends them the final bracket, and drops the tournament after 30 seconds.
func (m *Manager) completeTournament(t *tournament.Tournament, how string) {
	m.clearTournamentIDs(t)
	m.broadcastTournamentState(t)
	m.hook("tournament:complete-sent")
	_, champName := t.GetChampion()
	log.Printf("[tournament] %s complete%s! Champion: %q", t.Code, how, champName)
	time.AfterFunc(30*time.Second, func() {
		m.tournamentMgr.RemoveTournament(t)
		log.Printf("[tournament] %s cleaned up", t.Code)
	})
}
