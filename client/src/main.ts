import Phaser from 'phaser';
import { SocketManager } from './network/socket';
import { createStatsPoller } from './network/stats';
import { SynthAudio } from './audio/SynthAudio';
import { GameScene, holdMessagesUntilSceneReady, setOnLeaveSpectate, setOnPauseChanged, stopHoldingMessages } from './scenes/GameScene';
import { GameOverScene, setOnPlayAgain } from './scenes/GameOverScene';
import type { GameStartPayload, QueueStatusPayload, ErrorPayload, RematchStatusPayload, MatchListPayload, GameEndPayload, TournamentCreatedPayload, TournamentStatePayload, BracketMatchInfo, PrivateLobbyCreatedPayload } from './types/messages';
import { TournamentState } from './types/messages';
import { ContinueGate } from './tournament/continueGate';

// DOM elements
const lobby = document.getElementById('lobby')!;
const gameContainer = document.getElementById('game-container')!;
const nameInput = document.getElementById('name-input') as HTMLInputElement;
const joinBtn = document.getElementById('join-btn') as HTMLButtonElement;
const queueStatus = document.getElementById('queue-status')!;
const lastResult = document.getElementById('last-result')!;
const matchList = document.getElementById('match-list')!;
const noMatches = document.getElementById('no-matches')!;
const refreshMatchesBtn = document.getElementById('refresh-matches-btn')!;
const createTournamentBtn = document.getElementById('create-tournament-btn')!;
const tournamentCodeInput = document.getElementById('tournament-code-input') as HTMLInputElement;
const joinTournamentBtn = document.getElementById('join-tournament-btn')!;
const tournamentLobby = document.getElementById('tournament-lobby')!;
const tournamentCodeDisplay = document.getElementById('tournament-code-display')!;
const tournamentSlots = document.querySelectorAll('.tournament-slot');
const startTournamentBtn = document.getElementById('start-tournament-btn')!;
const leaveTournamentBtn = document.getElementById('leave-tournament-btn')!;
const tournamentBracket = document.getElementById('tournament-bracket')!;
const bracketDisplay = document.getElementById('bracket-display')!;
const bracketStatus = document.getElementById('bracket-status')!;
const bracketContinue = document.getElementById('bracket-continue')!;
const bracketHeader = document.getElementById('bracket-header')!;
const championCelebration = document.getElementById('champion-celebration')!;
const championText = document.getElementById('champion-text')!;
const championRecap = document.getElementById('champion-recap')!;
const newTournamentBtn = document.getElementById('new-tournament-btn')!;
const bracketCloseBtn = document.getElementById('bracket-close-btn')!;
const bracketCloseBtnPending = document.getElementById('bracket-close-btn-pending')!;

// Pause menu DOM
const pauseMenu = document.getElementById('pause-menu')!;
const pauseResumeBtn = document.getElementById('pause-resume-btn')!;
const pauseSpectatorLinkBtn = document.getElementById('pause-spectator-link-btn')!;
const pauseSoundBtn = document.getElementById('pause-sound-btn')!;
const pauseLeaveBtn = document.getElementById('pause-leave-btn')!;
const pauseLinkStatus = document.getElementById('pause-link-status')!;
const pauseTauntLabel = document.getElementById('pause-taunt-label')!;

// Private lobby DOM
const createPrivateBtn = document.getElementById('create-private-btn')!;
const privateScoreSelect = document.getElementById('private-score-select') as HTMLSelectElement;
const privateCodeInput = document.getElementById('private-code-input') as HTMLInputElement;
const joinPrivateBtn = document.getElementById('join-private-btn')!;
const privateLobby = document.getElementById('private-lobby')!;
const privateCodeDisplay = document.getElementById('private-code-display')!;
const privateScoreValue = document.getElementById('private-score-value')!;
const privateSlotHost = document.getElementById('private-slot-host')!;
const cancelPrivateBtn = document.getElementById('cancel-private-btn')!;

// Lobby controls toggle
const controlsToggleBtn = document.getElementById('controls-toggle-btn')!;
const controlsPanel = document.getElementById('controls-panel')!;

let phaserGame: Phaser.Game | null = null;

// Destroys the Phaser game and stops holding messages for its game scene,
// which may not have been created yet.
function destroyGame(): void {
  stopHoldingMessages();
  phaserGame?.destroy(true);
  phaserGame = null;
}
let playerName = '';
let currentRoomId = '';
let isSpectating = false;
let matchListInterval: number | null = null;
let currentTournamentCode = '';
let isPaused = false;
let inPrivateLobby = false;
// Host's CONTINUE click, pending until the bracket moves on.
const continueGate = new ContinueGate();
let lastTournamentState: TournamentStatePayload | null = null;

// --- Mobile device detection ---
// Use pointer/hover media query to detect phones/tablets (touch-primary devices).
// This excludes desktop touchscreens which have hover:hover + pointer:fine.
const isMobileDevice = window.matchMedia('(hover: none) and (pointer: coarse)').matches;

// --- Mobile HUD elements ---
const mobileHud = document.getElementById('mobile-hud')!;
const mobilePauseBtn = document.getElementById('mobile-pause-btn')!;
const mobileControlsInfo = document.getElementById('controls-mobile-info');
const desktopControlsInfo = document.getElementById('controls-desktop-info');
const pauseControlsDesktop = document.getElementById('pause-controls-desktop')!;
const pauseControlsMobile = document.getElementById('pause-controls-mobile')!;
const pauseFooterText = document.getElementById('pause-footer-text')!;

// --- Socket setup ---
const socket = SocketManager.getInstance();
socket.connect();

// NOTE: Main _connected/_disconnected handlers are at bottom of file (after all DOM setup)

// --- Name validation helper ---
function requireName(): string | null {
  const name = nameInput.value.trim();
  if (!name) {
    nameInput.focus();
    nameInput.setAttribute('placeholder', 'Name required!');
    // Shake animation
    nameInput.animate([
      { transform: 'translateX(0)' },
      { transform: 'translateX(-6px)' },
      { transform: 'translateX(6px)' },
      { transform: 'translateX(-4px)' },
      { transform: 'translateX(4px)' },
      { transform: 'translateX(0)' },
    ], { duration: 350, easing: 'ease-out' });
    setTimeout(() => {
      nameInput.setAttribute('placeholder', 'Enter your name');
    }, 2000);
    return null;
  }
  return name;
}

// --- Lobby logic ---
joinBtn.addEventListener('click', () => {
  const name = requireName();
  if (!name) return;
  playerName = name;
  nameInput.value = playerName;
  const sent = socket.send('join_queue', { name: playerName });
  if (sent) {
    joinBtn.disabled = true;
    queueStatus.textContent = 'Searching for opponent...';
    queueStatus.style.color = '';
  } else {
    queueStatus.textContent = 'Not connected. Retrying...';
    queueStatus.style.color = '#f87171';
  }
});

// Allow Enter key to join
nameInput.addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && !joinBtn.disabled) {
    joinBtn.click();
  }
});

// --- HTML escape helper ---
function escapeHtml(text: string): string {
  const div = document.createElement('div');
  div.textContent = text;
  return div.innerHTML;
}

// --- Match list polling ---
function startMatchListPolling(): void {
  if (matchListInterval) clearInterval(matchListInterval);
  matchListInterval = window.setInterval(() => {
    if (!lobby.classList.contains('hidden')) {
      socket.send('list_matches', {});
    } else {
      if (matchListInterval) {
        clearInterval(matchListInterval);
        matchListInterval = null;
      }
    }
  }, 5000);
}

// --- Refresh matches button ---
refreshMatchesBtn.addEventListener('click', () => {
  socket.send('list_matches', {});
});

// --- Tournament buttons ---
createTournamentBtn.addEventListener('click', () => {
  const name = requireName();
  if (!name) return;
  playerName = name;
  nameInput.value = playerName;
  socket.send('create_tournament', { name: playerName });
});

joinTournamentBtn.addEventListener('click', () => {
  const code = tournamentCodeInput.value.trim().toUpperCase();
  if (!code) return;
  const name = requireName();
  if (!name) return;
  playerName = name;
  nameInput.value = playerName;
  socket.send('join_tournament', { code, name: playerName });
});

tournamentCodeInput.addEventListener('keydown', (e) => {
  if (e.key === 'Enter') joinTournamentBtn.click();
});

startTournamentBtn.addEventListener('click', () => {
  socket.send('start_tournament', {});
});

// Creating or joining a tournament takes the player out of the match queue,
// so a search started before that is over once they are back in the lobby.
function resetQueueControls(): void {
  joinBtn.disabled = false;
  queueStatus.textContent = '';
  queueStatus.style.color = '';
}

leaveTournamentBtn.addEventListener('click', () => {
  socket.send('leave_tournament', {});
  tournamentLobby.classList.add('hidden');
  currentTournamentCode = '';
  lastTournamentState = null;
  continueGate.reset();
  lobby.classList.remove('hidden');
  resetQueueControls();
});

// Return to lobby from bracket (both Complete and pending buttons)
function returnToLobbyFromBracket(): void {
  // Tell server we're leaving the tournament
  socket.send('leave_tournament', {});
  tournamentBracket.classList.add('hidden');
  championCelebration.classList.add('hidden');
  currentTournamentCode = '';
  lastTournamentState = null;
  continueGate.reset();
  lobby.classList.remove('hidden');
  resetQueueControls();
  socket.send('list_matches', {});
  startMatchListPolling();
}

bracketCloseBtn.addEventListener('click', returnToLobbyFromBracket);
bracketCloseBtnPending.addEventListener('click', returnToLobbyFromBracket);

// New tournament button — create a fresh tournament from champion screen
newTournamentBtn.addEventListener('click', () => {
  tournamentBracket.classList.add('hidden');
  championCelebration.classList.add('hidden');
  currentTournamentCode = '';
  socket.send('create_tournament', { name: playerName });
});

// --- Private lobby buttons ---
createPrivateBtn.addEventListener('click', () => {
  const name = requireName();
  if (!name) return;
  playerName = name;
  nameInput.value = playerName;
  const scoreToWin = parseInt(privateScoreSelect.value, 10) || 11;
  socket.send('create_private', { name: playerName, scoreToWin });
});

joinPrivateBtn.addEventListener('click', () => {
  const code = privateCodeInput.value.trim().toUpperCase();
  if (!code) return;
  const name = requireName();
  if (!name) return;
  playerName = name;
  nameInput.value = playerName;
  socket.send('join_private', { code, name: playerName });
});

privateCodeInput.addEventListener('keydown', (e) => {
  if (e.key === 'Enter') joinPrivateBtn.click();
});

cancelPrivateBtn.addEventListener('click', () => {
  socket.send('leave_private', {});
  privateLobby.classList.add('hidden');
  inPrivateLobby = false;
  lobby.classList.remove('hidden');
});

// --- Private lobby socket listeners ---
socket.on('private_lobby_created', (payload: PrivateLobbyCreatedPayload) => {
  inPrivateLobby = true;
  privateCodeDisplay.textContent = payload.code;
  privateScoreValue.textContent = String(payload.scoreToWin);
  privateSlotHost.textContent = playerName;
  privateLobby.classList.remove('hidden');
  lobby.classList.add('hidden');
});

// --- Lobby controls toggle ---
controlsToggleBtn.addEventListener('click', () => {
  const isOpen = !controlsPanel.classList.contains('hidden');
  controlsPanel.classList.toggle('hidden');
  controlsToggleBtn.textContent = isOpen ? 'HOW TO PLAY ▸' : 'HOW TO PLAY ▾';
});

// --- Match list handler ---
socket.on('match_list', (payload: MatchListPayload) => {
  matchList.innerHTML = '';
  if (payload.matches.length === 0) {
    noMatches.classList.remove('hidden');
  } else {
    noMatches.classList.add('hidden');
    for (const match of payload.matches) {
      const card = document.createElement('div');
      card.className = 'bg-neutral-900 border border-neutral-800 rounded px-3 py-2.5';
      card.innerHTML = `
        <div class="flex items-center justify-between gap-2">
          <div class="min-w-0 flex-1">
            <div class="flex items-center gap-1 text-sm">
              <span class="text-cyan-400 font-bold truncate max-w-[90px] inline-block align-bottom">${escapeHtml(match.player1Name)}</span>
              <span class="text-neutral-600 flex-shrink-0">vs</span>
              <span class="text-fuchsia-400 font-bold truncate max-w-[90px] inline-block align-bottom">${escapeHtml(match.player2Name)}</span>
            </div>
            <div class="flex items-center gap-2 mt-1 text-xs">
              <span class="text-neutral-400 font-bold">${match.p1Score} - ${match.p2Score}</span>
              ${match.spectatorCount > 0 ? `<span class="text-neutral-600">\u{1F441} ${match.spectatorCount}</span>` : ''}
            </div>
          </div>
          <button class="watch-btn flex-shrink-0 text-xs bg-neutral-800 hover:bg-neutral-700 text-neutral-300 px-3 py-1.5 rounded cursor-pointer transition-colors" data-room-id="${match.roomId}">WATCH</button>
        </div>
      `;
      matchList.appendChild(card);
    }
    // Wire up watch buttons
    matchList.querySelectorAll('.watch-btn').forEach(btn => {
      btn.addEventListener('click', () => {
        const roomId = (btn as HTMLElement).dataset.roomId;
        if (roomId) {
          socket.send('spectate_match', { roomId });
        }
      });
    });
  }
});

socket.on('queue_status', (payload: QueueStatusPayload) => {
  if (payload.status === 'waiting') {
    queueStatus.textContent = `Waiting for opponent... (${payload.playersInQueue} in queue)`;
  } else if (payload.status === 'left') {
    queueStatus.textContent = '';
    joinBtn.disabled = false;
  }
});

socket.on('error', (payload: ErrorPayload) => {
  // If in private lobby and it expired, dismiss overlay
  if (inPrivateLobby && payload.code === 'LOBBY_EXPIRED') {
    privateLobby.classList.add('hidden');
    inPrivateLobby = false;
    lobby.classList.remove('hidden');
  }
  queueStatus.textContent = payload.message;
  // Only re-enable join if we're on the lobby screen (not mid-game)
  if (!lobby.classList.contains('hidden')) {
    joinBtn.disabled = false;
  }
});

// --- Game start: hide lobby, create Phaser ---
socket.on('game_start', (payload: GameStartPayload) => {
  hidePauseMenu();
  queueStatus.textContent = '';
  lobby.classList.add('hidden');
  tournamentBracket.classList.add('hidden');
  tournamentLobby.classList.add('hidden');
  privateLobby.classList.add('hidden');
  inPrivateLobby = false;
  continueGate.reset(); // Reset so next bracket view shows CONTINUE, not stale STARTING...
  gameContainer.classList.remove('hidden');
  currentRoomId = payload.roomId;
  isSpectating = payload.isSpectator || false;

  // Stop match list polling
  if (matchListInterval) {
    clearInterval(matchListInterval);
    matchListInterval = null;
  }

  // Destroy any existing Phaser instance to prevent leaks
  if (phaserGame) {
    destroyGame();
    gameContainer.innerHTML = '';
  }

  holdMessagesUntilSceneReady();
  phaserGame = new Phaser.Game({
    type: Phaser.AUTO,
    width: payload.arena.width,
    height: payload.arena.height,
    parent: 'game-container',
    backgroundColor: '#0a0a2e',
    scene: [GameScene, GameOverScene],
    scale: {
      mode: Phaser.Scale.FIT,
      autoCenter: Phaser.Scale.NO_CENTER, // CSS flex on #game-container handles centering
    },
    input: {
      touch: true,
    },
  });

  // Pass game start data to the first scene (include isSpectator and isTournament)
  phaserGame.scene.start('GameScene', { ...payload, isTournament: !!currentTournamentCode });

  // Show mobile HUD on touch devices during gameplay
  if (isMobileDevice) {
    mobileHud.classList.remove('hidden');
  }
});

// --- Rematch accepted: destroy Phaser, game_start will arrive shortly ---
socket.on('rematch_status', (payload: RematchStatusPayload) => {
  if (payload.status === 'accepted') {
    currentRoomId = '';
    isSpectating = false;
    if (phaserGame) {
      destroyGame();
    }
    mobileHud.classList.add('hidden');
    gameContainer.innerHTML = '';
    // Don't show lobby — game_start is about to arrive
  }
});

// --- Play Again / Return to Lobby: destroy Phaser, show lobby ---
setOnPlayAgain(() => {
  const wasSpectating = isSpectating;
  currentRoomId = '';
  isSpectating = false;
  if (phaserGame) {
    destroyGame();
  }
  gameContainer.classList.add('hidden');
  mobileHud.classList.add('hidden');
  gameContainer.innerHTML = '';
  lobby.classList.remove('hidden');

  // Start match list polling
  socket.send('list_matches', {});
  startMatchListPolling();

  if (wasSpectating) {
    // Spectators just return to lobby
    joinBtn.disabled = false;
  } else {
    // Players: auto re-queue
    lastResult.textContent = 'Ready for another round?';
    setTimeout(() => { lastResult.textContent = ''; }, 3000);
    socket.send('join_queue', { name: playerName });
    joinBtn.disabled = true;
    queueStatus.textContent = 'Searching for opponent...';
  }
});

// --- Spectator/tournament leave callback (used by GameScene) ---
setOnLeaveSpectate(() => {
  hidePauseMenu();
  isSpectating = false;
  currentRoomId = '';
  if (phaserGame) {
    destroyGame();
  }
  gameContainer.classList.add('hidden');
  mobileHud.classList.add('hidden');
  gameContainer.innerHTML = '';

  if (currentTournamentCode) {
    // Tournament: show bracket with latest state
    tournamentBracket.classList.remove('hidden');
    lobby.classList.add('hidden');
    if (lastTournamentState) {
      updateTournamentUI(lastTournamentState);
    }
  } else {
    lobby.classList.remove('hidden');
    socket.send('list_matches', {});
    startMatchListPolling();
    joinBtn.disabled = false;
  }
});

// --- Server-authoritative pause callback (used by GameScene) ---
setOnPauseChanged((paused: boolean) => {
  if (paused) {
    showPauseMenu();
  } else {
    hidePauseMenu();
  }
});

// --- Game end handler ---
// Regular spectators see GameOverScene in Phaser before returning to lobby.
// Tournament participants (players + spectators) go back to bracket view.
// GameScene's handleGameEnd calls onLeaveSpectate for tournament matches,
// which handles Phaser cleanup. This handler is a safety net to ensure
// the bracket is always visible after a tournament game ends.
socket.on('game_end', (payload: GameEndPayload) => {
  // Hide mobile HUD and pause menu on game end
  mobileHud.classList.add('hidden');
  hidePauseMenu();

  if (currentTournamentCode) {
    // Ensure bracket is visible for any tournament participant
    tournamentBracket.classList.remove('hidden');
    lobby.classList.add('hidden');
  }
});

// --- Tournament socket listeners ---
// Leaves every tournament and game view for the lobby. The server ends any
// active match before it cancels a tournament, so nothing is left running.
function exitTournamentToLobby(message: string): void {
  currentTournamentCode = '';
  lastTournamentState = null;
  continueGate.reset();
  // Destroy Phaser if a game is running
  if (phaserGame) {
    destroyGame();
  }

  // Clean up all tournament & game UI
  hidePauseMenu();
  mobileHud.classList.add('hidden');
  isSpectating = false;
  currentRoomId = '';
  tournamentBracket.classList.add('hidden');
  tournamentLobby.classList.add('hidden');
  championCelebration.classList.add('hidden');
  gameContainer.classList.add('hidden');
  gameContainer.innerHTML = '';
  lobby.classList.remove('hidden');
  resetQueueControls();
  lastResult.textContent = message;
  lastResult.style.color = '#f87171';
  setTimeout(() => { lastResult.textContent = ''; lastResult.style.color = ''; }, 4000);
  socket.send('list_matches', {});
  startMatchListPolling();
}

socket.on('tournament_cancelled', () => {
  // A player who left has already gone back to the lobby; the server
  // tells them too, which older pages rely on.
  if (!currentTournamentCode) return;
  exitTournamentToLobby('Tournament cancelled — a player left');
});

socket.on('tournament_created', (payload: TournamentCreatedPayload) => {
  currentTournamentCode = payload.code;
  tournamentCodeDisplay.textContent = payload.code;
  tournamentLobby.classList.remove('hidden');
  lobby.classList.add('hidden');
});

socket.on('tournament_state', (payload: TournamentStatePayload) => {
  currentTournamentCode = payload.code;
  lastTournamentState = payload; // Always save latest state for bracket re-render

  // Don't show bracket overlay while a game is actively running
  const gameIsActive = phaserGame !== null && !gameContainer.classList.contains('hidden');
  if (gameIsActive && payload.state !== TournamentState.Lobby && payload.state !== TournamentState.Complete) {
    // Game is in progress — just track the code, don't show bracket
    return;
  }

  updateTournamentUI(payload);
});

function updateTournamentUI(payload: TournamentStatePayload): void {
  if (payload.state === TournamentState.Lobby) {
    // Show tournament lobby
    tournamentLobby.classList.remove('hidden');
    tournamentBracket.classList.add('hidden');
    tournamentCodeDisplay.textContent = payload.code;

    // Update slots
    tournamentSlots.forEach((slot, i) => {
      if (i < payload.participants.length) {
        const p = payload.participants[i];
        (slot as HTMLElement).textContent = p.name;
        (slot as HTMLElement).className = 'tournament-slot bg-neutral-800 border border-cyan-400 rounded p-3 text-sm text-cyan-400 font-bold h-12 flex items-center justify-center';
      } else {
        (slot as HTMLElement).textContent = 'Waiting...';
        (slot as HTMLElement).className = 'tournament-slot bg-neutral-900 border border-neutral-700 rounded p-3 text-sm text-neutral-500 h-12 flex items-center justify-center';
      }
    });

    // Show START button only for host when full
    const myId = SocketManager.getInstance().myId;
    if (payload.hostId === myId && payload.participants.length === 4) {
      startTournamentBtn.classList.remove('hidden');
    } else {
      startTournamentBtn.classList.add('hidden');
    }
  } else {
    // Tournament in progress or complete -- show bracket
    tournamentLobby.classList.add('hidden');
    tournamentBracket.classList.remove('hidden');
    lobby.classList.add('hidden');

    renderBracket(payload);

    if (payload.state === TournamentState.Complete) {
      // Ensure Phaser is cleaned up when tournament completes
      if (phaserGame) {
        destroyGame();
        gameContainer.classList.add('hidden');
        gameContainer.innerHTML = '';
      }

      // Hide normal bracket header and status, show champion celebration
      bracketHeader.classList.add('hidden');
      bracketCloseBtnPending.classList.add('hidden');
      bracketStatus.textContent = '';
      bracketContinue.innerHTML = '';

      // Set champion name
      championText.textContent = payload.championName || 'CHAMPION';

      // Build match recap from bracket data
      const recapLines: string[] = [];
      if (payload.semiFinal1?.winnerId) {
        const sf1 = payload.semiFinal1;
        const w1 = sf1.winnerId === sf1.player1?.id ? sf1.player1?.name : sf1.player2?.name;
        recapLines.push(`<p>SF1: <span class="text-neutral-300">${escapeHtml(sf1.player1?.name || '?')}</span> <span class="text-neutral-500">${sf1.p1Score ?? 0}-${sf1.p2Score ?? 0}</span> <span class="text-neutral-300">${escapeHtml(sf1.player2?.name || '?')}</span> \u2192 <span class="text-green-400">${escapeHtml(w1 || '?')}</span></p>`);
      }
      if (payload.semiFinal2?.winnerId) {
        const sf2 = payload.semiFinal2;
        const w2 = sf2.winnerId === sf2.player1?.id ? sf2.player1?.name : sf2.player2?.name;
        recapLines.push(`<p>SF2: <span class="text-neutral-300">${escapeHtml(sf2.player1?.name || '?')}</span> <span class="text-neutral-500">${sf2.p1Score ?? 0}-${sf2.p2Score ?? 0}</span> <span class="text-neutral-300">${escapeHtml(sf2.player2?.name || '?')}</span> \u2192 <span class="text-green-400">${escapeHtml(w2 || '?')}</span></p>`);
      }
      if (payload.finalMatch?.winnerId) {
        const fin = payload.finalMatch;
        recapLines.push(`<p>Final: <span class="text-neutral-300">${escapeHtml(fin.player1?.name || '?')}</span> <span class="text-neutral-500">${fin.p1Score ?? 0}-${fin.p2Score ?? 0}</span> <span class="text-neutral-300">${escapeHtml(fin.player2?.name || '?')}</span></p>`);
      }
      championRecap.innerHTML = recapLines.join('');

      // Show celebration
      championCelebration.classList.remove('hidden');
    } else {
      // Hide champion celebration, show normal bracket UI
      championCelebration.classList.add('hidden');
      bracketHeader.classList.remove('hidden');
      // Show "Leave Tournament" button for all players between matches
      bracketCloseBtnPending.classList.remove('hidden');

      // Build detailed status message with player names
      const sf1 = payload.semiFinal1;
      const sf2 = payload.semiFinal2;
      const sf1Done = !!sf1?.winnerId;
      const sf2Done = !!sf2?.winnerId;
      let statusText = '';
      if (payload.state === TournamentState.SemiFinal1) {
        if (!sf1Done && sf1?.player1?.name && sf1?.player2?.name) {
          statusText = `\u2694 Semi-Final 1: ${sf1.player1.name} vs ${sf1.player2.name}`;
        } else if (sf1Done) {
          statusText = '\u2714 SF1 complete \u2014 Semi-Final 2 starting soon\u2026';
        }
      } else if (payload.state === TournamentState.SemiFinal2) {
        if (!sf2Done && sf2?.player1?.name && sf2?.player2?.name) {
          statusText = `\u2694 Semi-Final 2: ${sf2.player1.name} vs ${sf2.player2.name}`;
        } else if (sf2Done) {
          statusText = '\u2714 Semis complete \u2014 Final starting soon\u2026';
        }
      } else if (payload.state === TournamentState.Final) {
        const fin = payload.finalMatch;
        if (fin?.player1?.name && fin?.player2?.name) {
          statusText = `\u2694 Final: ${fin.player1.name} vs ${fin.player2.name}`;
        } else {
          statusText = '\u2694 Final in progress\u2026';
        }
      }
      bracketStatus.textContent = statusText;

      // Show Continue button for host or waiting message for others
      if (payload.waitingForContinue) {
        const myId = SocketManager.getInstance().myId;
        const isHost = myId === payload.hostId;
        if (isHost) {
          // If we already sent continue, keep showing "STARTING..." to avoid duplicate sends
          if (continueGate.pending(payload)) {
            bracketContinue.innerHTML = `
              <button class="bg-gradient-to-r from-[#00f5ff] to-[#00c8ff] text-black font-bold px-8 py-3 rounded-lg text-lg opacity-50 pointer-events-none cursor-not-allowed tracking-wider">
                STARTING...
              </button>
            `;
          } else {
            bracketContinue.innerHTML = `
              <button id="bracket-continue-btn" class="bg-gradient-to-r from-[#00f5ff] to-[#00c8ff] text-black font-bold px-8 py-3 rounded-lg text-lg hover:shadow-[0_0_20px_rgba(0,245,255,0.3)] transition-all duration-200 cursor-pointer tracking-wider">
                CONTINUE
              </button>
            `;
            const continueBtn = document.getElementById('bracket-continue-btn')!;
            continueBtn.addEventListener('click', () => {
              socket.send('continue_tournament', {});
              continueGate.markSent(payload);
              continueBtn.textContent = 'STARTING...';
              continueBtn.classList.add('opacity-50', 'pointer-events-none');
            });
          }
        } else {
          bracketContinue.innerHTML = `
            <p class="text-neutral-500 text-sm animate-pulse">Waiting for host to continue\u2026</p>
          `;
        }
      } else {
        // Match started or state advanced — reset the flag
        continueGate.reset();

        // Check if there's an active match and we're NOT one of the players in it
        const myId = SocketManager.getInstance().myId;
        let activeMatch: BracketMatchInfo | undefined;
        if (payload.state === TournamentState.SemiFinal1) activeMatch = payload.semiFinal1;
        else if (payload.state === TournamentState.SemiFinal2) activeMatch = payload.semiFinal2;
        else if (payload.state === TournamentState.Final) activeMatch = payload.finalMatch;

        const isActivePlayer = activeMatch &&
          (activeMatch.player1?.id === myId || activeMatch.player2?.id === myId);

        if (payload.activeRoomId && activeMatch && !activeMatch.winnerId && !isActivePlayer) {
          // Non-playing participant: show "Watch Match" button
          const roomId = payload.activeRoomId;
          bracketContinue.innerHTML = `
            <button id="bracket-watch-btn" class="bg-white/[0.06] border border-white/10 text-neutral-300 font-bold px-8 py-3 rounded-lg text-sm hover:border-[#00f5ff]/40 hover:text-[#00f5ff] transition-all duration-200 cursor-pointer tracking-wider">
              WATCH MATCH
            </button>
          `;
          const watchBtn = document.getElementById('bracket-watch-btn')!;
          watchBtn.addEventListener('click', () => {
            socket.send('spectate_match', { roomId });
          });
        } else {
          bracketContinue.innerHTML = '';
        }
      }
    }
  }
}

function renderBracket(payload: TournamentStatePayload): void {
  const sf1 = payload.semiFinal1;
  const sf2 = payload.semiFinal2;
  const final_ = payload.finalMatch;

  // Status badge for a match
  const statusBadge = (match?: BracketMatchInfo, isActive?: boolean) => {
    if (!match) return '';
    if (match.winnerId) return '<span class="text-[10px] text-green-400 uppercase tracking-wider">\u2714 Complete</span>';
    if (isActive) return '<span class="text-[10px] text-yellow-400 uppercase tracking-wider animate-pulse">\u25B6 Now Playing</span>';
    return '<span class="text-[10px] text-neutral-600 uppercase tracking-wider">Upcoming</span>';
  };

  // Single player row within a match box
  const playerRow = (match: BracketMatchInfo, isP1: boolean) => {
    const player = isP1 ? match.player1 : match.player2;
    const name = player?.name || '?';
    const hasResult = !!match.winnerId;
    const isWinner = hasResult && match.winnerId === player?.id;
    const score = isP1 ? (match.p1Score ?? 0) : (match.p2Score ?? 0);

    let nameColor = isP1 ? 'text-cyan-400' : 'text-fuchsia-400';
    if (hasResult) {
      nameColor = isWinner ? 'text-green-400' : 'text-neutral-600';
    }

    return `
      <div class="flex items-center justify-between py-1">
        <span class="${nameColor} text-sm font-bold truncate max-w-[120px]">${isWinner ? '\u2714 ' : ''}${escapeHtml(name)}</span>
        ${hasResult ? `<span class="text-neutral-400 text-sm font-mono ml-2">${score}</span>` : ''}
      </div>
    `;
  };

  // Full match box
  const matchBox = (label: string, match?: BracketMatchInfo, isActive?: boolean) => {
    if (!match) {
      return `
        <div class="bg-white/[0.02] border border-dashed border-white/[0.08] rounded-lg p-3 w-[180px]">
          <div class="text-[10px] text-neutral-600 uppercase tracking-wider mb-2">${label}</div>
          <div class="text-neutral-600 text-xs text-center py-2">TBD</div>
        </div>
      `;
    }
    const hasResult = !!match.winnerId;
    const borderColor = isActive ? 'border-yellow-400/70' : (hasResult ? 'border-green-500/40' : 'border-white/[0.08]');
    const glowClass = isActive ? 'shadow-[0_0_15px_rgba(250,204,0,0.1)]' : '';

    return `
      <div class="bg-white/[0.03] border ${borderColor} rounded-lg p-3 w-[180px] ${glowClass}">
        <div class="flex items-center justify-between mb-1">
          <span class="text-[10px] text-neutral-500 uppercase tracking-wider">${label}</span>
          ${statusBadge(match, isActive)}
        </div>
        <div class="border-t border-white/[0.06] mt-1 pt-1">
          ${playerRow(match, true)}
          <div class="border-t border-white/[0.04]"></div>
          ${playerRow(match, false)}
        </div>
      </div>
    `;
  };

  // Horizontal connector line
  const hLine = () => `<div class="w-6 border-t-2 border-white/[0.1] flex-shrink-0"></div>`;

  // Build symmetric bracket:
  //   SF1 ──── Final ──── SF2
  const isSF1Active = payload.state === TournamentState.SemiFinal1 && !sf1?.winnerId;
  const isSF2Active = payload.state === TournamentState.SemiFinal2 && !sf2?.winnerId;
  const isFinalActive = payload.state === TournamentState.Final && !final_?.winnerId;

  bracketDisplay.innerHTML = `
    <div class="flex items-center justify-center gap-0">
      <!-- Left: SF1 -->
      <div>
        ${matchBox('Semi-Final 1', sf1, isSF1Active)}
      </div>

      <!-- Left connector -->
      ${hLine()}

      <!-- Center: Final -->
      <div>
        ${matchBox('Final', final_, isFinalActive)}
      </div>

      <!-- Right connector -->
      ${hLine()}

      <!-- Right: SF2 -->
      <div>
        ${matchBox('Semi-Final 2', sf2, isSF2Active)}
      </div>
    </div>
  `;
}

// --- Pause menu ---
function showPauseMenu(): void {
  if (!phaserGame || lobby.classList.contains('hidden') === false) return; // Only pause during game
  isPaused = true;
  pauseMenu.classList.remove('hidden');
  mobileHud.classList.add('hidden'); // Hide mobile HUD behind pause menu
  pauseLinkStatus.classList.add('hidden');
  pauseSoundBtn.textContent = SynthAudio.isMuted() ? 'SOUND: OFF' : 'SOUND: ON';
  // Adjust for spectator mode
  if (isSpectating) {
    pauseSpectatorLinkBtn.classList.add('hidden');
    pauseTauntLabel.textContent = 'React\u2002😈 🔥 😂 💀 👋 GG';
    pauseLeaveBtn.textContent = 'STOP WATCHING';
  } else {
    pauseSpectatorLinkBtn.classList.remove('hidden');
    pauseTauntLabel.textContent = 'Taunt\u2002😈 🔥 😂 💀 👋 GG';
    pauseLeaveBtn.textContent = 'LEAVE MATCH';
  }
  // Toggle desktop/mobile controls in pause menu
  if (isMobileDevice) {
    pauseControlsDesktop.classList.add('hidden');
    pauseControlsMobile.classList.remove('hidden');
    pauseFooterText.textContent = 'Tap ⏸ to resume';
  } else {
    pauseControlsDesktop.classList.remove('hidden');
    pauseControlsMobile.classList.add('hidden');
    pauseFooterText.textContent = 'Press ESC to resume';
  }
}

function hidePauseMenu(): void {
  isPaused = false;
  pauseMenu.classList.add('hidden');
  // Restore mobile HUD when game resumes
  if (isMobileDevice && phaserGame && !gameContainer.classList.contains('hidden')) {
    mobileHud.classList.remove('hidden');
  }
}

// ESC key toggles pause menu during game
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') {
    if (isSpectating) {
      // Spectators: local-only pause menu (can't pause server game)
      if (isPaused) {
        hidePauseMenu();
      } else if (phaserGame && gameContainer.classList.contains('hidden') === false) {
        showPauseMenu();
      }
    } else if (phaserGame && gameContainer.classList.contains('hidden') === false) {
      // Players: send pause toggle to server (server-authoritative)
      socket.send('pause_game', {});
    }
  }
});

pauseResumeBtn.addEventListener('click', () => {
  if (isSpectating) {
    // Spectators: local-only pause menu
    hidePauseMenu();
  } else {
    // Players: send unpause to server
    socket.send('pause_game', {});
  }
});

// --- Mobile HUD: pause button ---
mobilePauseBtn.addEventListener('click', (e) => {
  e.stopPropagation(); // Don't let the tap affect the game canvas
  if (isPaused) {
    // Resume
    if (isSpectating) {
      hidePauseMenu();
    } else {
      socket.send('pause_game', {});
    }
  } else if (phaserGame && !gameContainer.classList.contains('hidden')) {
    if (isSpectating) {
      showPauseMenu();
    } else {
      socket.send('pause_game', {});
    }
  }
});

// --- Mobile HUD: taunt buttons ---
document.querySelectorAll('.mobile-taunt-btn').forEach(btn => {
  btn.addEventListener('click', (e) => {
    e.stopPropagation();
    if (isPaused) return;
    const tauntId = parseInt((btn as HTMLElement).dataset.taunt || '1', 10);
    if (isSpectating) {
      socket.send('spectator_reaction', { reactionId: tauntId });
    } else {
      socket.send('taunt', { tauntId });
    }
  });
});

pauseSpectatorLinkBtn.addEventListener('click', () => {
  if (!currentRoomId) return;
  const url = `${window.location.origin}${window.location.pathname}?watch=${currentRoomId}`;
  navigator.clipboard.writeText(url).then(() => {
    pauseLinkStatus.textContent = 'Link copied to clipboard!';
    pauseLinkStatus.classList.remove('hidden');
    setTimeout(() => { pauseLinkStatus.classList.add('hidden'); }, 2500);
  }).catch(() => {
    // Fallback: select text for manual copy
    pauseLinkStatus.textContent = url;
    pauseLinkStatus.classList.remove('hidden');
  });
});

pauseSoundBtn.addEventListener('click', () => {
  const nowMuted = SynthAudio.toggleMute();
  pauseSoundBtn.textContent = nowMuted ? 'SOUND: OFF' : 'SOUND: ON';
});

pauseLeaveBtn.addEventListener('click', () => {
  hidePauseMenu();
  mobileHud.classList.add('hidden'); // Hide HUD before returning to lobby
  if (isSpectating) {
    // Leave spectator mode — same cleanup as setOnLeaveSpectate callback
    socket.send('leave_spectate', {});
    isSpectating = false;
    currentRoomId = '';
    if (phaserGame) {
      destroyGame();
    }
    gameContainer.classList.add('hidden');
    gameContainer.innerHTML = '';
    if (currentTournamentCode) {
      // Tournament: show bracket with latest state
      tournamentBracket.classList.remove('hidden');
      lobby.classList.add('hidden');
      if (lastTournamentState) {
        updateTournamentUI(lastTournamentState);
      }
    } else {
      lobby.classList.remove('hidden');
      socket.send('list_matches', {});
      startMatchListPolling();
      joinBtn.disabled = false;
    }
  } else {
    if (currentTournamentCode) {
      // Tournament: leaving a match means leaving the tournament entirely,
      // which cancels it for everyone.
      socket.send('leave_tournament', {});
      exitTournamentToLobby('You left the tournament');
    } else {
      // Regular match: forfeit
      socket.send('leave_match', {});
      currentRoomId = '';
      isSpectating = false;
      if (phaserGame) {
        destroyGame();
      }
      gameContainer.classList.add('hidden');
      gameContainer.innerHTML = '';
      lobby.classList.remove('hidden');
      lastResult.textContent = 'You left the match';
      setTimeout(() => { lastResult.textContent = ''; }, 3000);
      joinBtn.disabled = false;
      socket.send('list_matches', {});
      startMatchListPolling();
    }
  }
});

// --- Auto-spectate from URL query param ---
function checkAutoSpectate(): void {
  const params = new URLSearchParams(window.location.search);
  const watchRoomId = params.get('watch');
  if (watchRoomId) {
    // Clean URL
    const cleanUrl = window.location.origin + window.location.pathname;
    window.history.replaceState({}, '', cleanUrl);
    // Wait for connection, then spectate
    const trySpectate = () => {
      socket.send('spectate_match', { roomId: watchRoomId });
    };
    // If already connected, spectate immediately; otherwise wait for one connect
    if (socket.connected) {
      trySpectate();
    } else {
      const onceConnected = () => {
        socket.off('_connected', onceConnected);
        trySpectate();
      };
      socket.on('_connected', onceConnected);
    }
  }
}

// --- Server welcome: set client identity ---
socket.on('welcome', (payload: { id: string }) => {
  socket.setIdentity(payload.id, socket.myName || '');
});

// --- Connection status ---
// --- Connection status (single consolidated handler) ---
// The server ends a match, spectating, a lobby or a tournament spot as soon as
// the connection drops, and a reconnect is a new player to it. Anything still
// on screen from before is dead, so go back to the lobby and say why.
socket.on('_reconnected', () => {
  const wasPlaying = phaserGame !== null && !isSpectating;
  const wasInTournament = currentTournamentCode !== '';
  hidePauseMenu();
  mobileHud.classList.add('hidden');
  if (phaserGame) {
    destroyGame();
  }
  gameContainer.classList.add('hidden');
  gameContainer.innerHTML = '';
  currentRoomId = '';
  isSpectating = false;
  currentTournamentCode = '';
  lastTournamentState = null;
  continueGate.reset();
  inPrivateLobby = false;
  tournamentBracket.classList.add('hidden');
  tournamentLobby.classList.add('hidden');
  championCelebration.classList.add('hidden');
  privateLobby.classList.add('hidden');
  lobby.classList.remove('hidden');
  if (wasPlaying || wasInTournament) {
    lastResult.textContent = wasPlaying
      ? 'Connection lost. That match has ended.'
      : 'Connection lost. You have left the tournament.';
    lastResult.style.color = '#f87171';
    setTimeout(() => { lastResult.textContent = ''; lastResult.style.color = ''; }, 5000);
  }
});

socket.on('_connected', () => {
  queueStatus.textContent = '';
  queueStatus.style.color = '';
  joinBtn.disabled = false;
  socket.send('list_matches', {});
  startMatchListPolling();
});

socket.on('_disconnected', () => {
  joinBtn.disabled = true;
  if (!lobby.classList.contains('hidden')) {
    queueStatus.textContent = 'Reconnecting...';
    queueStatus.style.color = '#f87171';
  } else {
    queueStatus.textContent = 'Disconnected from server';
  }
  // Dismiss private lobby overlay on disconnect
  if (inPrivateLobby) {
    privateLobby.classList.add('hidden');
    inPrivateLobby = false;
    lobby.classList.remove('hidden');
  }
});

socket.on('_reconnect_failed', () => {
  queueStatus.textContent = 'Connection lost. Refresh the page.';
  queueStatus.style.color = '#f87171';
  joinBtn.disabled = false;
});

// --- Live stats (players online, games, queue) ---
// The server renders the line as a small HTML fragment of numbers. It is only
// polled while the lobby is on screen in a visible tab.
const liveStats = document.getElementById('live-stats');
const refreshLiveStats = createStatsPoller({
  fetchStats: async () => {
    // A request that hangs must not stop later polls.
    const signal = typeof AbortSignal.timeout === 'function' ? AbortSignal.timeout(4000) : undefined;
    const res = await fetch('/api/stats', { signal });
    return res.ok ? res.text() : null;
  },
  shouldPoll: () => !!liveStats && !document.hidden && !lobby.classList.contains('hidden'),
  render: (html) => { liveStats!.innerHTML = html; },
});
refreshLiveStats();
window.setInterval(refreshLiveStats, 5000);
document.addEventListener('visibilitychange', refreshLiveStats);
// Refresh as soon as the lobby comes back instead of up to 5 s later.
new MutationObserver(refreshLiveStats).observe(lobby, { attributes: true, attributeFilter: ['class'] });

// --- Touch device: toggle control info panels ---
if (isMobileDevice) {
  if (desktopControlsInfo) desktopControlsInfo.classList.add('hidden');
  if (mobileControlsInfo) mobileControlsInfo.classList.remove('hidden');
}

// Check for auto-spectate on load
checkAutoSpectate();
