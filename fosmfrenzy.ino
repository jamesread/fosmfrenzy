// FOSM Festive Frenzy - arcade button reaction game controller (prototype 2).
//
// Arduino Mega 2560, six illuminated arcade buttons, USB serial link to the
// desktop app. Buttons light up at random; pressing a lit button scores a
// point, pressing an unlit button counts as a miss.
//
// Built to run unattended for hours: a hardware watchdog recovers hangs,
// serial output never blocks the game loop, every line carries a checksum,
// events can be replayed after a lost line, and each boot announces a fresh
// boot id so the app can tell a reboot from a glitch. See AGENTS.md for the
// protocol.
//
// The test commands ("test ...") are part of the production build on
// purpose, for live debugging of the lights and switches.

#include <avr/io.h>
#include <avr/wdt.h>
#include <string.h>

#include "types.h"

// ---- Hardware -------------------------------------------------------------

const byte BUTTON_COUNT = 6;
// Button n's light is LED_PINS[n-1] (MOSFET IN1-IN6 are D4-D9, active
// HIGH). The order follows how the lights were plugged in, mapped with
// "fosmctl led" on 2026-11-29. Buttons are numbered by position on the
// board, bottom-left (1) to top-right (6); colours R G R G R G. Buttons 2
// and 5 swapped places on the production board (2026-11-29), so their
// light and switch pins swapped here too.
const byte LED_PINS[BUTTON_COUNT] = {9, 8, 4, 5, 6, 7};
const byte BUTTON_PINS[BUTTON_COUNT] = {43, 45, 44, 42, 46, 47};  // switch NO; COM to GND. Mapped 2026-11-29 (T3); mirror in desktop arduino.ButtonPins
const byte UNUSED_OUTPUT_PINS[] = {10, 11};                       // MOSFET IN7, IN8 (no load)

// "test inputs" watches every pin in this range so miswiring shows up.
const byte PROBE_FIRST_PIN = 40;
const byte PROBE_LAST_PIN = 49;
const byte PROBE_COUNT = PROBE_LAST_PIN - PROBE_FIRST_PIN + 1;

const unsigned long BAUD = 1000000;  // exact on a 16 MHz 2560 and the 16U2

// ---- Game tuning ----------------------------------------------------------

const unsigned long DEBOUNCE_MS = 30;
const unsigned long DEFAULT_DURATION_MS = 30000;
const unsigned long MIN_DURATION_MS = 1000;
const unsigned long MAX_DURATION_MS = 600000;

// Lit windows shrink linearly from the START values to the END values over
// the course of a game, so it gets harder towards the end.
const unsigned int LIT_MIN_START_MS = 900;
const unsigned int LIT_MAX_START_MS = 1600;
const unsigned int LIT_MIN_END_MS = 450;
const unsigned int LIT_MAX_END_MS = 900;
const unsigned int GAP_MIN_MS = 250;
const unsigned int GAP_MAX_MS = 1400;
const unsigned int FIRST_TARGET_DELAY_MS = 600;
// Up to this many lights can be lit at once. The allowance ramps up over
// the game: one light in the first part, the full number by the last.
// "start <ms> <maxlit>" overrides it per game (1..MAX_LIT_LIMIT).
const byte DEFAULT_MAX_LIT = 3;
const byte MAX_LIT_LIMIT = BUTTON_COUNT - 1;  // always leave one dark

const unsigned long STATUS_PLAYING_MS = 100;
const unsigned long STATUS_IDLE_MS = 250;  // also the link heartbeat
const unsigned long CHASE_STEP_MS = 300;
const unsigned long PROBE_SCAN_MS = 5;
const unsigned long DIAG_EVERY_MS = 5000;
const unsigned long HOST_LOST_MS = 10000;  // the app pings every second

// Reported in hello so every log says which build was running. Bump it on
// every upload that goes near the real hardware.
#define FW_VERSION "p2-20261129g"

// ---- Reset cause ----------------------------------------------------------

// Captured before main() so the watchdog can be disabled straight away
// (after a watchdog reset it stays armed at its shortest timeout).
uint8_t resetFlags __attribute__((section(".noinit")));

void captureResetFlags() __attribute__((naked, used, section(".init3")));
void captureResetFlags() {
  resetFlags = MCUSR;
  MCUSR = 0;
  wdt_disable();
}

const __FlashStringHelper *resetCause() {
  if (resetFlags & _BV(WDRF)) return F("wdt");
  if (resetFlags & _BV(BORF)) return F("brownout");
  if (resetFlags & _BV(EXTRF)) return F("ext");
  if (resetFlags & _BV(PORF)) return F("power");
  return F("unknown");
}

// ---- Game state -----------------------------------------------------------

// WAITING is the boot state: the lights chase until the app says hello,
// so power and every light can be checked at a glance without a laptop.
// The controller also falls back to WAITING if no host command arrives
// for HOST_LOST_MS while no game is running, so a chase at the event
// means "the app is not talking to the button box".
enum GameState : byte { IDLE, PLAYING, FINISHED, TEST, WAITING };
const byte NO_TARGET = 0xFF;

GameState state = IDLE;
unsigned int bootId = 0;
unsigned long gameNumber = 0;
unsigned long gameStartedAt = 0;
unsigned long gameDurationMs = DEFAULT_DURATION_MS;
unsigned long gameEndedElapsed = 0;
unsigned long lastStartId = 0;  // dedupes retried "start ... #id" commands

unsigned int score = 0;
unsigned int misses = 0;
unsigned int expired = 0;

// Lit targets: litMask bit i is button i. Each has its own lit window.
byte litMask = 0;
byte lastLit = NO_TARGET;      // most recently lit (status "target")
byte previousTarget = NO_TARGET;  // most recently cleared (not relit next)
unsigned long targetLitAt[BUTTON_COUNT];
unsigned int targetLitFor[BUTTON_COUNT];
unsigned long nextTargetAt = 0;
byte maxLit = DEFAULT_MAX_LIT;

bool ledOn[BUTTON_COUNT];
bool stablePressed[BUTTON_COUNT];
bool lastRawPressed[BUTTON_COUNT];
unsigned long lastRawChangeAt[BUTTON_COUNT];

// Test mode.
bool chaseOn = false;
byte chaseIndex = 0;
unsigned long chaseStepAt = 0;
bool probeOn = false;
unsigned int probeReported = 0;  // bit n = pin PROBE_FIRST_PIN+n is LOW
unsigned long probeScanAt = 0;

// Diagnostics.
unsigned long maxLoopUs = 0;
unsigned long lastLoopAt = 0;
unsigned int rxErrors = 0;
unsigned int txDropped = 0;

// Switch health counters since boot, reported in "D" lines. A clean switch
// makes about two raw edges per press; many more means bounce or noise,
// and edges with no presses mean a floating or noisy input.
unsigned long rawEdges[BUTTON_COUNT];
unsigned long stablePresses[BUTTON_COUNT];
unsigned long lastLedChangeAt = 0;  // any light switching, for crosstalk checks
unsigned long lastDiagAt = 0;

bool statusDirty = true;
unsigned long lastHostAt = 0;  // last valid command from the host
unsigned long lastStatusAt = 0;

// ---- Event ring -----------------------------------------------------------
//
// Sequence numbers increase monotonically since boot and are never reset.
// The ring always holds a contiguous run of sequence numbers ending at
// eventSeq, so an entry can be found from its seq directly. Events are sent
// from the ring by pumpEvents(); "replay N" rewinds the send cursor.

const byte EVENT_CAPACITY = 32;
GameEvent events[EVENT_CAPACITY];
byte eventNext = 0;
byte eventCount = 0;
unsigned long eventSeq = 0;
unsigned long sendCursor = 1;  // next seq to transmit

void recordEvent(unsigned long now, byte type, byte button,
                 unsigned int reactionMs) {
  GameEvent &e = events[eventNext];
  e.seq = ++eventSeq;
  e.timeMs = now - gameStartedAt;
  e.reactionMs = reactionMs;
  e.type = type;
  e.button = button;
  eventNext = (eventNext + 1) % EVENT_CAPACITY;
  if (eventCount < EVENT_CAPACITY) ++eventCount;
  statusDirty = true;
}

void clearEvents() {
  eventCount = 0;
  eventNext = 0;
  sendCursor = eventSeq + 1;
}

// ---- Serial output --------------------------------------------------------
//
// Lines are built in a Line, sealed with an XOR checksum ("*XX\n") and
// queued whole into txRing. pumpTx() moves bytes to the UART only while it
// has room, so nothing in loop() ever waits on the host. If the queue is
// full a line is refused rather than truncated.

const unsigned int TX_CAPACITY = 1024;
char txRing[TX_CAPACITY];
unsigned int txHead = 0;
unsigned int txTail = 0;
unsigned int txCount = 0;

bool queueLine(Line &line) {
  line.seal();
  if (line.overflow || TX_CAPACITY - txCount < line.len) {
    ++txDropped;
    return false;
  }
  for (byte i = 0; i < line.len; ++i) {
    txRing[txHead] = line.buf[i];
    txHead = (txHead + 1) % TX_CAPACITY;
  }
  txCount += line.len;
  return true;
}

void pumpTx() {
  int room = Serial.availableForWrite();
  while (room-- > 0 && txCount > 0) {
    Serial.write(txRing[txTail]);
    txTail = (txTail + 1) % TX_CAPACITY;
    --txCount;
  }
}

void flushTxBlocking() {
  while (txCount > 0) pumpTx();
  Serial.flush();
}

// ---- Messages -------------------------------------------------------------

char stateLetter() {
  switch (state) {
    case PLAYING: return 'p';
    case FINISHED: return 'f';
    case TEST: return 't';
    case WAITING: return 'w';
    default: return 'i';
  }
}

char eventLetter(byte type) {
  switch (type) {
    case EV_HIT: return 'h';
    case EV_MISS: return 'm';
    default: return 't';
  }
}

unsigned long gameElapsed(unsigned long now) {
  if (state == PLAYING) return now - gameStartedAt;
  if (state == FINISHED) return gameEndedElapsed;
  return 0;
}

bool sendHello() {
  Line l;
  l.print(F("H fosm 2 mega2560 "));
  l.print(BUTTON_COUNT);
  l.print(' ');
  l.print(bootId);
  l.print(' ');
  l.print(resetCause());
  l.print(' ');
  l.print(resetFlags, HEX);
  l.print(F(" " FW_VERSION));
  return queueLine(l);
}

bool sendStatus(unsigned long now) {
  unsigned long elapsed = gameElapsed(now);
  unsigned long remaining =
    state == PLAYING && elapsed < gameDurationMs ? gameDurationMs - elapsed : 0;
  byte ledMask = 0;
  byte pressMask = 0;
  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    if (ledOn[i]) ledMask |= 1 << i;
    if (stablePressed[i]) pressMask |= 1 << i;
  }

  Line l;
  l.print(F("S "));
  l.print(stateLetter());
  l.print(' ');
  l.print(gameNumber);
  l.print(' ');
  l.print(score);
  l.print(' ');
  l.print(misses);
  l.print(' ');
  l.print(expired);
  l.print(' ');
  l.print(gameDurationMs);
  l.print(' ');
  l.print(elapsed);
  l.print(' ');
  l.print(remaining);
  l.print(' ');
  l.print(litMask == 0 || lastLit == NO_TARGET ? 0 : lastLit + 1);
  l.print(' ');
  l.print(ledMask);
  l.print(' ');
  l.print(pressMask);
  l.print(' ');
  l.print(eventSeq);
  l.print(' ');
  l.print(maxLoopUs);
  l.print(' ');
  l.print(now);
  l.print(' ');
  l.print(bootId);
  l.print(' ');
  l.print(rxErrors);
  l.print(' ');
  l.print(txDropped);
  return queueLine(l);
}

bool sendDiag(unsigned long now) {
  Line l;
  l.print(F("D "));
  l.print(now);
  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    l.print(' ');
    l.print(rawEdges[i]);
  }
  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    l.print(' ');
    l.print(stablePresses[i]);
  }
  return queueLine(l);
}

void pumpDiag(unsigned long now) {
  if (now - lastDiagAt < DIAG_EVERY_MS) return;
  if (sendDiag(now)) lastDiagAt = now;
}

bool sendEvent(const GameEvent &e) {
  Line l;
  l.print(F("E "));
  l.print(e.seq);
  l.print(' ');
  l.print(eventLetter(e.type));
  l.print(' ');
  l.print(e.button + 1);
  l.print(' ');
  l.print(e.timeMs);
  l.print(' ');
  l.print(e.type == EV_TIMEOUT ? 0 : e.reactionMs);
  return queueLine(l);
}

// The raw bytes of the line being handled, kept so a rejected line can be
// reported in hex for debugging (see reject()).
char rejectCopy[16];
byte rejectLen = 0;

void ack(unsigned long id, const __FlashStringHelper *error) {
  Line l;
  l.print(F("A "));
  l.print(id);
  if (error) {
    l.print(F(" err "));
    l.print(error);
  } else {
    l.print(F(" ok"));
  }
  queueLine(l);
}

// Counts and reports a bad command line, with up to 16 of its bytes in hex
// ("got=6865..."), so the host log shows exactly what arrived.
void reject(unsigned long id, const __FlashStringHelper *error) {
  ++rxErrors;
  Line l;
  l.print(F("A "));
  l.print(id);
  l.print(F(" err "));
  l.print(error);
  l.print(F(" got="));
  for (byte i = 0; i < rejectLen; ++i) {
    byte b = (byte)rejectCopy[i];
    if (b < 0x10) l.print('0');
    l.print(b, HEX);
  }
  queueLine(l);
}

// Sends events from sendCursor onwards while there is queue space.
void pumpEvents() {
  unsigned long oldest = eventSeq - eventCount + 1;
  if (sendCursor < oldest) sendCursor = oldest;  // overwritten; app sees a gap
  while (sendCursor <= eventSeq) {
    byte back = eventSeq - sendCursor + 1;  // 1 = newest
    const GameEvent &e =
      events[(eventNext + EVENT_CAPACITY - back) % EVENT_CAPACITY];
    if (!sendEvent(e)) return;
    ++sendCursor;
  }
}

void pumpStatus(unsigned long now) {
  unsigned long every = state == PLAYING ? STATUS_PLAYING_MS : STATUS_IDLE_MS;
  if (!statusDirty && now - lastStatusAt < every) return;
  if (sendStatus(now)) {
    statusDirty = false;
    lastStatusAt = now;
  }
}

// ---- Helpers --------------------------------------------------------------

void setLed(byte i, bool on) {
  if (ledOn[i] != on) {
    statusDirty = true;
    lastLedChangeAt = millis();
  }
  ledOn[i] = on;
  digitalWrite(LED_PINS[i], on ? HIGH : LOW);
}

void allLedsOff() {
  for (byte i = 0; i < BUTTON_COUNT; ++i) setLed(i, false);
}

unsigned int lerpMs(unsigned int from, unsigned int to,
                    unsigned long pos, unsigned long span) {
  if (pos >= span) return to;
  long delta = (long)to - (long)from;
  return (unsigned int)((long)from + delta * (long)pos / (long)span);
}


byte litCount() {
  byte n = 0;
  for (byte i = 0; i < BUTTON_COUNT; ++i) n += (litMask >> i) & 1;
  return n;
}

// How many lights may be lit now: 1 at the start, rising evenly to maxLit
// (with maxLit 3: thirds of the game allow 1, 2, then 3).
byte litAllowed(unsigned long now) {
  unsigned long elapsed = now - gameStartedAt;
  if (elapsed >= gameDurationMs) return maxLit;
  byte n = 1 + (byte)(elapsed * maxLit / gameDurationMs);
  return n > maxLit ? maxLit : n;
}

// The gap before the next light shrinks as more lights are allowed, so the
// board actually fills up to the allowance (lit windows are shorter than
// the base gap late in the game).
void scheduleNextTarget(unsigned long now) {
  nextTargetAt = now + random(GAP_MIN_MS, GAP_MAX_MS + 1) / litAllowed(now);
}

void clearTarget(byte i) {
  if (!(litMask & (1 << i))) return;
  litMask &= ~(1 << i);
  setLed(i, false);
  previousTarget = i;
}

void clearTargets() {
  for (byte i = 0; i < BUTTON_COUNT; ++i) clearTarget(i);
  litMask = 0;
  lastLit = NO_TARGET;
}

void lightRandomTarget(unsigned long now) {
  // Pick uniformly among the dark buttons, skipping the one just cleared
  // when there is any other choice.
  byte choices[BUTTON_COUNT];
  byte n = 0;
  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    if (!(litMask & (1 << i)) && i != previousTarget) choices[n++] = i;
  }
  if (n == 0 && previousTarget != NO_TARGET && !(litMask & (1 << previousTarget))) {
    choices[n++] = previousTarget;
  }
  if (n == 0) return;
  byte pick = choices[random(n)];

  unsigned long elapsed = now - gameStartedAt;
  unsigned int lo = lerpMs(LIT_MIN_START_MS, LIT_MIN_END_MS,
                           elapsed, gameDurationMs);
  unsigned int hi = lerpMs(LIT_MAX_START_MS, LIT_MAX_END_MS,
                           elapsed, gameDurationMs);

  litMask |= 1 << pick;
  lastLit = pick;
  targetLitAt[pick] = now;
  targetLitFor[pick] = random(lo, hi + 1);
  setLed(pick, true);
}

void clearCounters() {
  score = 0;
  misses = 0;
  expired = 0;
  clearEvents();
}

void leaveTest() {
  chaseOn = false;
  probeOn = false;
}

void startGame(unsigned long now, unsigned long durationMs, byte lit) {
  leaveTest();
  clearTargets();
  maxLit = lit;
  allLedsOff();
  clearCounters();
  state = PLAYING;
  ++gameNumber;
  gameStartedAt = now;
  gameDurationMs = durationMs;
  gameEndedElapsed = 0;
  nextTargetAt = now + FIRST_TARGET_DELAY_MS;
  previousTarget = NO_TARGET;
  maxLoopUs = 0;
  statusDirty = true;
}

void finishGame(unsigned long now) {
  if (state != PLAYING) return;
  gameEndedElapsed = now - gameStartedAt;
  if (gameEndedElapsed > gameDurationMs) gameEndedElapsed = gameDurationMs;
  clearTargets();
  allLedsOff();
  state = FINISHED;
  statusDirty = true;
}

void resetToIdle() {
  leaveTest();
  clearTargets();
  allLedsOff();
  clearCounters();
  state = IDLE;
  statusDirty = true;
}

// ---- Input + game loop ----------------------------------------------------

void onPress(byte i, unsigned long now) {
  if (state != PLAYING) return;

  if (litMask & (1 << i)) {
    unsigned long reaction = now - targetLitAt[i];
    ++score;
    recordEvent(now, EV_HIT, i, reaction > 65535UL ? 65535U : reaction);
    bool wasFull = litCount() >= litAllowed(now);
    clearTarget(i);
    // A free slot refills after a gap, not instantly.
    if (wasFull) scheduleNextTarget(now);
  } else {
    ++misses;
    // For a miss, the extra field is the time since any light last
    // switched. Misses only a few ms after a switch point to electrical
    // crosstalk from the MOSFET board rather than a real press.
    unsigned long sinceLed = now - lastLedChangeAt;
    recordEvent(now, EV_MISS, i, sinceLed > 65535UL ? 65535U : sinceLed);
  }
}

void updateButtons(unsigned long now) {
  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    bool raw = digitalRead(BUTTON_PINS[i]) == LOW;

    if (raw != lastRawPressed[i]) {
      lastRawPressed[i] = raw;
      lastRawChangeAt[i] = now;
      ++rawEdges[i];
    }

    if (raw != stablePressed[i] &&
        now - lastRawChangeAt[i] >= DEBOUNCE_MS) {
      stablePressed[i] = raw;
      statusDirty = true;
      if (raw) {
        ++stablePresses[i];
        onPress(i, now);
      }
    }
  }
}

void updateGame(unsigned long now) {
  if (state != PLAYING) return;

  if (now - gameStartedAt >= gameDurationMs) {
    finishGame(now);
    return;
  }

  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    if ((litMask & (1 << i)) && now - targetLitAt[i] >= targetLitFor[i]) {
      bool wasFull = litCount() >= litAllowed(now);
      ++expired;
      recordEvent(now, EV_TIMEOUT, i, 0);
      clearTarget(i);
      if (wasFull) scheduleNextTarget(now);
    }
  }
  // Light one more after each gap while there is room.
  if (litCount() < litAllowed(now) && (long)(now - nextTargetAt) >= 0) {
    lightRandomTarget(now);
    scheduleNextTarget(now);
  }
}

// ---- Test mode ------------------------------------------------------------

unsigned int readProbePins() {
  unsigned int bits = 0;
  for (byte n = 0; n < PROBE_COUNT; ++n) {
    if (digitalRead(PROBE_FIRST_PIN + n) == LOW) bits |= 1U << n;
  }
  return bits;
}

bool sendProbe(byte n, bool low, unsigned long now) {
  Line l;
  l.print(F("I "));
  l.print(PROBE_FIRST_PIN + n);
  l.print(' ');
  l.print(low ? 1 : 0);
  l.print(' ');
  l.print(now);
  return queueLine(l);
}

void startProbe(unsigned long now) {
  probeOn = true;
  probeScanAt = now;
  probeReported = readProbePins();
  // Report every pin once so the host starts from a known picture.
  for (byte n = 0; n < PROBE_COUNT; ++n) {
    sendProbe(n, probeReported & (1U << n), now);
  }
}

void updateTest(unsigned long now) {
  if (state != TEST && state != WAITING) return;

  if (chaseOn && now - chaseStepAt >= CHASE_STEP_MS) {
    chaseStepAt = now;
    for (byte i = 0; i < BUTTON_COUNT; ++i) setLed(i, i == chaseIndex);
    chaseIndex = (chaseIndex + 1) % BUTTON_COUNT;
  }

  if (state == TEST && probeOn && now - probeScanAt >= PROBE_SCAN_MS) {
    probeScanAt = now;
    unsigned int bits = readProbePins();
    unsigned int changed = bits ^ probeReported;
    for (byte n = 0; n < PROBE_COUNT && changed; ++n) {
      unsigned int bit = 1U << n;
      if (!(changed & bit)) continue;
      // Only mark it reported once it is actually queued.
      if (!sendProbe(n, bits & bit, now)) break;
      probeReported ^= bit;
      changed &= ~bit;
    }
  }
}

void enterWaiting(unsigned long now) {
  leaveTest();
  clearTargets();
  allLedsOff();
  state = WAITING;
  chaseOn = true;
  chaseIndex = 0;
  chaseStepAt = now - CHASE_STEP_MS;  // first step now
  statusDirty = true;
}

void enterTest() {
  if (state == WAITING) chaseOn = false;
  if (state != TEST) {
    clearTargets();
    allLedsOff();
    state = TEST;
    statusDirty = true;
  }
}

// ---- Commands -------------------------------------------------------------
//
// One command per line. An optional " #<id>" is echoed in the ack, and an
// optional "*XX" checksum is verified when present, so a person can still
// type commands into a serial monitor.

const byte CMD_MAX = 48;
char cmdBuf[CMD_MAX];
byte cmdLen = 0;
bool cmdOverflow = false;

// Accept only unsigned decimal numbers that fit in 32 bits.
bool parseNumber(const char *value, unsigned long &result) {
  if (!value || *value == '\0') return false;
  unsigned long n = 0;
  for (; *value; ++value) {
    if (*value < '0' || *value > '9') return false;
    byte digit = *value - '0';
    if (n > (0xFFFFFFFFUL - digit) / 10) return false;
    n = n * 10 + digit;
  }
  result = n;
  return true;
}

int hexValue(char c) {
  if (c >= '0' && c <= '9') return c - '0';
  if (c >= 'A' && c <= 'F') return c - 'A' + 10;
  if (c >= 'a' && c <= 'f') return c - 'a' + 10;
  return -1;
}

bool parseSwitch(const char *s, bool &on) {
  if (!s) return false;
  if (!strcmp(s, "1") || !strcmp(s, "on")) {
    on = true;
    return true;
  }
  if (!strcmp(s, "0") || !strcmp(s, "off")) {
    on = false;
    return true;
  }
  return false;
}

void handleTest(unsigned long id, char **arg, byte argc, unsigned long now) {
  if (state == PLAYING) {
    ack(id, F("busy"));
    return;
  }
  const char *sub = argc > 0 ? arg[0] : "";

  if (!strcmp(sub, "off")) {
    resetToIdle();
    ack(id, nullptr);
    return;
  }

  if (!strcmp(sub, "chase")) {
    enterTest();
    chaseOn = true;
    chaseIndex = 0;
    chaseStepAt = now - CHASE_STEP_MS;  // first step now
    ack(id, nullptr);
    return;
  }

  if (!strcmp(sub, "led")) {
    unsigned long n;
    bool on;
    if (argc != 3 || !parseNumber(arg[1], n) || n < 1 || n > BUTTON_COUNT ||
        !parseSwitch(arg[2], on)) {
      ack(id, F("usage: test led <1-6> <0|1>"));
      return;
    }
    enterTest();
    chaseOn = false;
    setLed(n - 1, on);
    ack(id, nullptr);
    return;
  }

  if (!strcmp(sub, "leds")) {
    bool on;
    if (argc != 2 || !parseSwitch(arg[1], on)) {
      ack(id, F("usage: test leds <0|1>"));
      return;
    }
    enterTest();
    chaseOn = false;
    for (byte i = 0; i < BUTTON_COUNT; ++i) setLed(i, on);
    ack(id, nullptr);
    return;
  }

  if (!strcmp(sub, "inputs")) {
    bool on = true;
    if (argc == 2 && !parseSwitch(arg[1], on)) {
      ack(id, F("usage: test inputs [0|1]"));
      return;
    }
    enterTest();
    ack(id, nullptr);
    if (on) {
      startProbe(now);
    } else {
      probeOn = false;
    }
    return;
  }

  if (!strcmp(sub, "wdt")) {
    // Proves the watchdog recovers a hung loop (and that the bootloader
    // copes with a watchdog reset). The board reboots in about a second.
    allLedsOff();
    ack(id, nullptr);
    flushTxBlocking();
    for (;;) {
    }
  }

  ack(id, F("unknown test"));
}

void handleCommand(char *line, unsigned long now) {
  rejectLen = 0;
  for (const char *p = line; *p && rejectLen < sizeof(rejectCopy); ++p) {
    rejectCopy[rejectLen++] = *p;
  }

  // Optional trailing checksum.
  char *star = strrchr(line, '*');
  if (star) {
    int hi = hexValue(star[1]);
    int lo = hi < 0 ? -1 : hexValue(star[2]);
    if (lo < 0 || star[3] != '\0') {
      reject(0, F("checksum"));
      return;
    }
    byte x = 0;
    for (char *p = line; p < star; ++p) x ^= (byte)*p;
    if (x != (byte)(hi << 4 | lo)) {
      reject(0, F("checksum"));
      return;
    }
    *star = '\0';
  }

  // Optional "#id".
  unsigned long id = 0;
  char *hash = strchr(line, '#');
  if (hash) {
    char *end = hash + 1;
    while (*end && *end != ' ') ++end;
    *end = '\0';
    if (!parseNumber(hash + 1, id)) {
      reject(0, F("bad id"));
      return;
    }
    *hash = '\0';
  }

  char *tok[6];
  byte n = 0;
  for (char *t = strtok(line, " "); t && n < 6; t = strtok(nullptr, " ")) {
    tok[n++] = t;
  }
  if (n == 0) return;  // blank line
  const char *cmd = tok[0];
  lastHostAt = now;

  if (!strcmp(cmd, "ping")) {
    ack(id, nullptr);
  } else if (!strcmp(cmd, "hello")) {
    if (state == WAITING) resetToIdle();  // the app is here: stop the chase
    ack(id, nullptr);
    sendHello();
    statusDirty = true;
  } else if (!strcmp(cmd, "status")) {
    ack(id, nullptr);
    statusDirty = true;
  } else if (!strcmp(cmd, "start")) {
    unsigned long duration = DEFAULT_DURATION_MS;
    unsigned long lit = DEFAULT_MAX_LIT;
    if (n > 3 || (n >= 2 && (!parseNumber(tok[1], duration) ||
                             duration < MIN_DURATION_MS ||
                             duration > MAX_DURATION_MS))) {
      ack(id, F("bad duration"));
      return;
    }
    if (n == 3 && (!parseNumber(tok[2], lit) || lit < 1 || lit > MAX_LIT_LIMIT)) {
      ack(id, F("bad maxlit"));
      return;
    }
    // A retried start (same id) must not restart the game.
    if (id == 0 || id != lastStartId) {
      lastStartId = id;
      startGame(now, duration, (byte)lit);
    }
    ack(id, nullptr);
  } else if (!strcmp(cmd, "stop")) {
    finishGame(now);
    ack(id, nullptr);
    statusDirty = true;
  } else if (!strcmp(cmd, "reset")) {
    resetToIdle();
    ack(id, nullptr);
  } else if (!strcmp(cmd, "replay")) {
    unsigned long since;
    if (n != 2 || !parseNumber(tok[1], since)) {
      ack(id, F("bad seq"));
      return;
    }
    sendCursor = since + 1;
    ack(id, nullptr);
  } else if (!strcmp(cmd, "test")) {
    handleTest(id, tok + 1, n - 1, now);
  } else {
    reject(id, F("unknown command"));
  }
}

void readCommands(unsigned long now) {
  // A bounded budget keeps a flood of input from starving the game loop.
  for (byte budget = 64; budget > 0 && Serial.available() > 0; --budget) {
    char ch = Serial.read();
    if (ch == '\n') {
      if (cmdOverflow) {
        ++rxErrors;
        ack(0, F("too long"));
      } else {
        cmdBuf[cmdLen] = '\0';
        handleCommand(cmdBuf, now);
      }
      cmdLen = 0;
      cmdOverflow = false;
    } else if (ch == '\r') {
      continue;
    } else if (cmdLen < CMD_MAX - 1) {
      cmdBuf[cmdLen++] = ch;
    } else {
      cmdOverflow = true;  // discard the rest of this line
    }
  }
}

// ---- Arduino entry points -------------------------------------------------

void setup() {
  for (byte i = 0; i < BUTTON_COUNT; ++i) {
    digitalWrite(LED_PINS[i], LOW);
    pinMode(LED_PINS[i], OUTPUT);
    ledOn[i] = false;
    stablePressed[i] = false;
    lastRawPressed[i] = false;
    lastRawChangeAt[i] = 0;
    rawEdges[i] = 0;
    stablePresses[i] = 0;
  }
  for (byte i = 0; i < sizeof(UNUSED_OUTPUT_PINS); ++i) {
    digitalWrite(UNUSED_OUTPUT_PINS[i], LOW);
    pinMode(UNUSED_OUTPUT_PINS[i], OUTPUT);
  }
  // Pull up every probe pin (the button pins are among them) so unused
  // ones read a steady HIGH instead of floating.
  for (byte p = PROBE_FIRST_PIN; p <= PROBE_LAST_PIN; ++p) {
    pinMode(p, INPUT_PULLUP);
  }

  // Floating analog pin noise plus boot timing is plenty for a game.
  unsigned long seed = micros();
  for (byte a = 0; a < 4; ++a) {
    seed = (seed << 7) ^ (seed >> 3) ^ analogRead(A15 - a);
  }
  randomSeed(seed);
  bootId = random(1, 65536);

  Serial.begin(BAUD);
  enterWaiting(millis());
  sendHello();

  wdt_enable(WDTO_1S);
}

void loop() {
  wdt_reset();

  unsigned long loopStart = micros();
  if (lastLoopAt != 0) {
    unsigned long gap = loopStart - lastLoopAt;
    if (gap > maxLoopUs) maxLoopUs = gap;
  }
  lastLoopAt = loopStart;

  unsigned long now = millis();
  updateButtons(now);
  updateGame(now);
  readCommands(now);
  if ((state == IDLE || state == FINISHED) && now - lastHostAt >= HOST_LOST_MS) {
    enterWaiting(now);
  }
  updateTest(now);
  pumpEvents();
  pumpStatus(now);
  pumpDiag(now);
  pumpTx();
}
