# AGENTS.md: FOSM Festive Frenzy arcade button game

## Purpose and status

A reaction game on six illuminated arcade buttons, for an audience of about 5-year-olds. An Arduino Mega 2560 runs the game (random lights, timing, scoring). A Go/Ebiten Linux desktop app (`desktop/`) talks to it over **USB serial** and shows the countdown, live score and results.

**Overriding requirement: reliability.** At the event the game must run for **3 hours with zero technical intervention**: no resets, no recovery, nobody to fix it. When choosing between options, reliability beats latency, which beats features. The test commands stay in the production firmware for live debugging.

**Deadlines:**
- **Install: Sat 5 Dec 2026.** On the day the only setup is "plug in USB and go".
- **Testing ends:** Fri 4 Dec at midnight.
- **Freezes:** firmware features by Wed 2 Dec, hardware on Thu 3 Dec; desktop app changes are allowed until Fri 4 Dec.
- **No spare parts:** if the Mega, the MOSFET board or the expansion board fails or is damaged, the project is over. Don't suggest ordering replacements. Prefer fixes that need no new parts (rewiring, firmware filters), and never risk the boards in tests.
- **No app autostart:** the user launches the app by hand (`make run`).
- **Schedule:** see `TESTPLAN.md`.

**Status: prototype 2 (2026-11-29).**
- **Board:** moved from an Uno with a W5100 Ethernet shield (HTTP API) to a Mega 2560 over USB serial.
- **Firmware:** uploaded and verified on hardware: protocol, acks, start dedupe, events, replay, test mode. Reopening the port doesn't reset the board.
- **Lights:** all six work and are remapped to physical order (TESTPLAN T1).
- **Switches:** grounds connected (barrier strip) and mapping done 2026-11-29.
- **Desktop app:** rewritten onto serial. Unit tests (`-race`) and the hardware game test pass. The UI was not visually checked in that session, because the agent's X session never mapped the window.
- **Test plan and analysis:** `TESTPLAN.md`, plus the JSONL logs and `fosmctl analyze`.

## Hardware

- **Controller:** Arduino Mega 2560 R3, USB `2341:0042`, at `/dev/serial/by-id/usb-Arduino__www.arduino.cc__0042_145333037313512062B0-if00` (→ `/dev/ttyACM0`).
- **Buttons:** six Glomora 100 mm 12 V illuminated arcade buttons. Numbered by position, bottom-left (1) to top-right (6); colours R G R G R G (buttons 2 and 5 swapped places on the production board, 2026-11-29).
- **LED driver:** eight-channel opto-isolated MOSFET board (Amazon UK ASIN `B0H9QZVJ22`), jumper on **H (active HIGH)**. Arduino 5 V/GND to its control `VCC`/`GND`; regulated 12 V to the load `VIN`/`GND`.
- **No Ethernet shield any more.**

### Pinout

| Button | Light pin (MOSFET) | Switch pin |
| --- | --- | --- |
| 1 (red) | D9 (IN6) | D43 |
| 2 (green) | D8 (IN5) | D45 |
| 3 (red) | D4 (IN1) | D44 |
| 4 (green) | D5 (IN2) | D42 |
| 5 (red) | D6 (IN3) | D46 |
| 6 (green) | D7 (IN4) | D47 |
| unused | D10 (IN7), D11 (IN8): driven LOW | |

- **Light pins:** MOSFET IN1–IN8 are wired to D4–D11. The light order follows how the lights were plugged in, mapped on 2026-11-29 with `fosmctl led N on`; entries 2 and 5 swapped in p2-20261129e when those buttons swapped places.
- **Switch pins:** mapped 2026-11-29 by pressing each button (T3); firmware p2-20261129d. The order lives in `BUTTON_PINS` (`fosmfrenzy.ino`) and `arduino.ButtonPins` (`desktop/internal/arduino/protocol.go`), and the two must match. All desktop code uses `arduino.ButtonPins`. Logs from before p2-20261129d label switches by the old order. The switches were first wired to NC by mistake and moved to NO.
- **Switch wiring:** each switch is wired NO → pin, COM → GND, NC unconnected. The pins use `INPUT_PULLUP`, so pressed = LOW.
- **Switch ground returns (fitted 2026-11-29):** the six COM wires go to a 12-way barrier terminal strip, positions bridged by its jumper bar. Two separate links run from the strip to two different Arduino GND terminals, so one loose link can't kill every button. Nothing from the 12 V side (MOSFET `OUT−`, supply negative) goes on this strip.
- **Changing the switch or light order:** update `BUTTON_PINS`/`LED_PINS` in the firmware (bump `FW_VERSION`) and `arduino.ButtonPins` in `desktop/internal/arduino/protocol.go`; the on-screen colours are `buttonLit`/`buttonDark` in `desktop/internal/game/draw.go`. All other desktop code reads `arduino.ButtonPins`.
- **Pull-ups:** D40–D49 are all pulled up, so spare pins read a steady HIGH and show up in input test mode if miswired.

## Firmware (`fosmfrenzy.ino` + `types.h`)

`types.h` holds `GameEvent` and the `Line` class. They live in a header because the Arduino builder puts auto-generated prototypes above any class defined in the `.ino`. The prototype 1 sketch is kept, for reference only, in `history/fosmfrenzy-prototype1.ino.txt`.

**Game rules** are unchanged from prototype 1:
- `start` resets the counters and plays for 30 s by default.
- Several random lights at once, each with its own lit window. The allowance ramps from 1 to `maxlit` (default 3, from the app's `max_lit` cvar) over the game: thirds allow 1, 2, 3. The lit window shrinks from 900–1600 ms down to 450–900 ms over the game. A new light comes on after a 250–1400 ms gap divided by the current allowance, only on a dark button, and not on the one that just went out. Pressing any lit button scores; pressing a dark one is a miss.
- A hit is +1 point. A press on an unlit button is a miss. A light that goes unpressed is a timeout.
- 30 ms debounce.

**Boot chase / host-lost chase (`WAITING`, state `w`):**
- The board boots chasing lights 1→6, so power, the 12 V supply and every light can be checked by eye with no laptop.
- `hello` ends the chase. The app sends it on connect and again whenever it sees state `w`.
- With no game running, if no valid command arrives for 10 s (`HOST_LOST_MS`), the board goes back to the chase. The app pings every second, so at the event a chase means "the app isn't talking to the box".
- `fosmctl status` and `watch` don't send `hello`, so they observe the chase without stopping it.
- `FW_VERSION` (currently `p2-20261129c`) is the last field of `hello`. Bump it on every upload.

**Reliability design:**
- **Hardware watchdog (1 s)**, reset once per `loop()`. `MCUSR` is captured in `.init3` and reported in `hello`. In practice it reads `0` / `unknown`, because the Mega's stk500v2 bootloader clears it first. A reboot is still detected through the boot id.
- **Serial output never blocks.** Lines are sealed into a 1 KB software TX ring and pumped only into free UART space. If the ring is full, a line is refused whole (counted in `txDropped`) rather than truncated.
- **Events live in a 32-entry ring** with a never-reset `seq`, and are sent from there. `replay N` rewinds the send cursor.
- **Fixed buffers only, no heap.** Commands are capped at 48 bytes. A rejected line is answered with a hex dump of its first 16 bytes (`got=…`).
- **Retried starts are harmless.** `start … #id` with a repeated id re-acks without restarting the game.
- **Switch health counters:** raw edges and debounced presses per button, sent every 5 s as `D` lines. For a miss, the event's last field is the ms since any light last switched, which exposes crosstalk.

**Timing:** the worst `loop()` pass is about 3–4 ms during play, almost all of it formatting the status line's numbers. It reaches about 9 ms when `test inputs` sends its ten-line snapshot. That is harmless against the 30 ms debounce. Pin-change interrupts are not available on D42–D47.

### Build and upload

Arduino IDE 2.3.11 is an AppImage (`~/Downloads/arduino-ide_2.3.11_Linux_64bit.AppImage`) with `arduino-cli` bundled inside. When the IDE is running, find the binary with `ps aux | grep arduino-cli`. Otherwise extract it:

```bash
~/Downloads/arduino-ide_2.3.11_Linux_64bit.AppImage --appimage-extract 'resources/app/lib/backend/resources/arduino-cli'
CLI=./squashfs-root/resources/app/lib/backend/resources/arduino-cli
$CLI --config-file ~/.arduinoIDE/arduino-cli.yaml compile -b arduino:avr:mega --output-dir /tmp/fosm-build .
$CLI --config-file ~/.arduinoIDE/arduino-cli.yaml upload  -b arduino:avr:mega -p /dev/ttyACM0 --input-dir /tmp/fosm-build .
```

Nothing may hold the port during an upload: not the app, not `fosmctl`, not the IDE Serial Monitor. After an upload, avrdude leaves `HUPCL` set, so the next open resets the board once.

## Serial protocol (1,000,000 baud, 8N1)

The rate is exact on the 16 MHz 2560 and the 16U2. Every line is ASCII and ends in `*XX` + `\n`, where `XX` is the XOR of the bytes before `*` as two hex digits. On commands the checksum is optional, so you can type into a serial monitor. The app always sends it.

**Controller → host:**

```
H fosm 2 mega2560 6 <boot> <reset-cause> <mcusr-hex> <fw>  hello: at boot and on request
S <st> <game> <score> <miss> <exp> <dur_ms> <elapsed> <remain> <target> <ledmask> <pressmask>
  <seq> <maxloop_us> <uptime_ms> <boot> <rx_errors> <tx_dropped>
                                     status: on change, every 100 ms in play, else every 250 ms (heartbeat)
E <seq> <h|m|t> <button> <time_ms> <x>                     event, sent immediately
                                     (x = reaction ms for a hit; ms since a light switched for a miss)
A <id> ok | A <id> err <reason> [got=<hex>]                command ack (id 0 if none was given)
I <pin> <1=LOW|0=HIGH> <uptime_ms>                         raw pin change, input test mode only
D <uptime_ms> <edges ×6> <presses ×6>                      switch health, every 5 s
```

- `st` is `i`, `p`, `f`, `t` or `w` (idle, playing, finished, test, waiting/chase).
- `target` and the bitmasks are 1-based buttons; mask bit 0 is button 1.
- The controller sends events before the status line that counts them. So a status whose `seq` is ahead of the last event received means an event line was lost.

**Host → controller:** `<command> [#id][*XX]`

| Command | Effect |
| --- | --- |
| `hello`, `status`, `ping` | Ack, plus the hello or a fresh status. `hello` also ends the boot chase. Any command resets the 10 s host-lost timer |
| `start [ms] [maxlit]` | New game, 1000–600000 ms (default 30000), with up to `maxlit` lights lit at once (1–5, default 3; ramps 1 → maxlit over the game). A repeated `#id` doesn't restart it |
| `stop` / `reset` | End the game keeping its score / go back to idle (also leaves test mode) |
| `replay <seq>` | Resend events after `seq` (as many as the ring still holds) |
| `test chase` | Lights 1→6 in a loop, 300 ms each |
| `test led <1-6> <0\|1>` / `test leds <0\|1>` | One light / all lights |
| `test inputs [0\|1]` | Stream `I` lines for D40–D49, starting with a snapshot of every pin |
| `test off` | Leave test mode |
| `test wdt` | Hang on purpose, to prove the watchdog (the board reboots in about 1 s) |

Test commands are refused (`err busy`) during a game.

### USB serial quirks (measured 2026-11-29)

- **Reset on open.** Opening the port raises DTR, and a DTR edge resets the Mega. `arduino.Open` clears `HUPCL`, so DTR stays up on close, and later opens (app restarts, reconnects) **don't** reset the board. Only the first open after power-up or after an upload resets it.
- **Bootloader trap.** Bytes sent while the bootloader runs keep the board in the bootloader. So nothing is written until a good line has been heard, which is `Conn.WaitReady`.
- **Junk at open.** Writing within a few ms of opening the port sometimes makes the 16U2 send a burst of the board's *own* recent output back into the 2560, which garbles the first command. That was the cause of the original 1.5–3 s `fosmctl` delays. The fix: wait for the first line, then send a bare `\n` to flush any fragment. The device's output never contains a command word, so such junk can't trigger anything.
- **Corrupted host→board bytes while the lights switch.** About 1 command in 1000 arrives damaged: a byte is dropped, or turned into junk plus a line break. All 9 cases on 2026-11-29 happened within a few ms of a light change, 7 of them on the chase step from light 5 to light 6. The board→host direction has had no damaged lines. That fits interference on RX0, which the 16U2 drives through a 1 kΩ resistor, while the 2560's TX pin drives its own line hard. The checksum rejects every damaged command. Game starts are retried by id, and replays recover events. A spare leading newline was tried and didn't help, so it was removed. `check` matches ping acks by id: it used to match them in order, so each lost ping added 500 ms to the round trip it showed. Root cause under test (bead jread-5cp.13).
- **Stale data after open.** For the first ~50 ms after opening, the kernel can deliver stale (even repeated) chunks of earlier output. These are logged as `rx_sync`, not counted as errors, and don't count as proof the board is alive.
- **ModemManager.** It runs on this laptop and has left the port alone so far. If it ever probes it, exclude the board with udev `ENV{ID_MM_DEVICE_IGNORE}="1"`.

## Desktop app (`desktop/`)

Go + Ebiten v2, following the jwr-game layout (no web target).

- **`internal/arduino`**: protocol parser and formatter (`protocol.go`), port open and find (`port_linux.go`: raw termios, no `HUPCL`, `TIOCEXCL`), and `Conn` (`conn.go`). `Conn` does journalled line I/O and implements the `WaitReady` rule above.
- **`internal/link`**: one goroutine owns the connection, and it never gives up.
  - **Reconnects:** silence over 1 s or a port error closes the port and reconnects with up to 1 s of backoff. It finds the board again via `/dev/serial/by-id` after a replug.
  - **Lost events:** replays them, from an event gap or from a status whose `seq` is ahead.
  - **Starts:** retries up to 3× with the same id. The start is confirmed by the ack, or by a status showing the new game. Events that arrive before that are held back, then delivered.
  - **Reboots:** reports a boot id change as `KindRebooted`.
  - **Pings:** sends `ping` every second. If **no ack of any kind arrives for 4 s**, it reconnects. That catches a dead host→controller direction even while status lines still arrive.
  - **Start ids** begin at a random value: the firmware remembers the last one until it reboots, and the board now survives app restarts.
- **`internal/session`**: pure state for the title → countdown → starting → playing → results flow.
  - The countdown is local, anchored to the start and resynced if it drifts more than 250 ms.
  - Hit and miss flashes.
  - `ApplyEvents` returns the new events, so sounds play on the event itself, not on a score change.
  - `ControllerRestarted()` abandons a game in progress.
- **`internal/game`**: Ebiten Update/Draw.
  - **Rendering speed:** don't call `vector.*` per frame for anything repeated. Ebiten tessellates every vector path on the CPU, and a few hundred antialiased circles held the game to about 22 fps on this laptop (i7-8665U). Per-frame shapes use the cached sprites in `sprites.go` (`drawDisc`, `drawRing`, `drawStarShape`, `drawButtonShape`); things that never move go in the static background. Since 2026-11-29 it holds 60 fps windowed and fullscreen. The `app_alive` log records carry `fps`; profile with `fosmfrenzy -port none -cpuprofile cpu.prof -screenshot x.png -screenshot-after 10s` and `go tool pprof -top`.
  - Space, Enter or a click starts a game; Esc ends the game or quits.
  - **F1 opens the button box test screen** (`testscreen.go`): keys 1–6 toggle a light, A turns all on, O all off, C chases, R resets counts. It shows live raw D40–D49 states, change counts, each button's pressed state and the `D` edge/press counters.
  - If the controller is found in test mode without the test screen open (for example `fosmctl` was left on), the app sends `test off`.
  - Baubles are drawn in each button's real colour.
  - `scene.go` draws the Christmas backdrop. The snowman's mood follows the score (`session.Mood()`, with `-mood` to preview), and Santa's sleigh is an easter egg (`santa.go`, with `-santa` to send him now). Both are unchanged from prototype 1.
- **`internal/audio`** + `assets/`: embedded MP3s made with the ElevenLabs MCP. `hit.mp3` and `miss.mp3` are sound effects; the announcer is text to speech, voice "Liam" (`TX3LPaxmHKxFdv7VOQHJ`, stability 0.4, style 0.4): `three`/`two`/`one` (one per countdown number, each under 1 s), `start` (on entering Playing), then on Playing → Results only (not an abandoned game) `finish`, `score_intro` ("Your score was:") and `score/NN.mp3` (00–60), or `high_score` above 60. `audio.Queue` plays the end-of-game clips back to back (150 ms gaps) from `Update`, and is cleared when the results screen is left. All clips are decoded at startup (~0.7 s).
- **`internal/cvar`**: `~/.config/fosmfrenzy/cvars.json` with `serial_port` (`auto`), `game_seconds`, `max_lit` (3; sent with each start, so it can be tuned without a firmware upload), `sfx_volume`, `display` and `fullscreen`.
  - `display` is `auto` (the last monitor when there are several; the first is the laptop's primary panel), an index, or part of a monitor name.
  - `fullscreen` is `auto` (fullscreen when on an external monitor), `on` or `off`.
  - `internal/game/display.go` re-checks the placement every 3 s, so a monitor plugged in late is picked up.
  - Flags: `-display`, `-fullscreen`, `-list-displays`.
  - **Event layout:** the game is fullscreen on the external monitor, and `fosmctl check -follow` runs on the laptop screen. The old keys `arduino_url` and `poll_ms` are ignored.
- **`internal/journal`**: the JSONL debug logs, `~/.local/state/fosmfrenzy/{app,fosmctl}.jsonl`. They record every serial line in and out with nanosecond timestamps, plus link, session, soak, `display` and `app_alive` (1 s heartbeat) events. They flush every 200 ms (so `check` can follow live), rotate at 64 MB (keeping 5) and never stop the program.
- **`internal/analyze`**: `fosmctl analyze`, which reports disconnects, reboots, damaged or rejected lines, heartbeat gaps, crosstalk, bounce, floating, noisy or stuck switches, and app memory growth. See `TESTPLAN.md`.
- **`cmd/fosmctl`**: CLI for testing and debugging the hardware.
  - **`check`** has two modes. **Follow** (automatic while the game app runs; `-follow` forces it at the event) tails `app.jsonl` read-only and never opens the port (`cmd/fosmctl/check_follow.go`). It adds a Game app section built from the app's `app_alive` (1 s), `display` and `session` records. **Direct** (no app running) opens the port itself, releases it the moment the app starts, and waits 5 s after the app exits before retaking it.
  - **`check`** is a live status board: init-style OK/WARN/FAIL/HUMAN lines for the game app, host, link, controller, every switch, the spare pins and the notifier (`check_notify.go`: process, config, delivery, outbox; never worse than WARN), redrawn every 250 ms (`cmd/fosmctl/check.go`). It runs on `internal/link`, so it survives unplugging and reboots. It keeps the controller in `test inputs` mode, and keys drive the lights. `-once 3s` prints one report and exits with status 1 if anything FAILs.
  - Lights: `chase`, `led N on|off`, `leds on|off`, `off`.
  - Switches and wiring: `inputs`, `crosstalk [s]`.
  - Diagnostics: `hello`, `status`, `game [ms]`, `watch`, `send …`, `wdt`, `analyze`.
  - It can't run while the app holds the port (`TIOCEXCL`); use F1 in the app instead.

- **`cmd/fosmnotify`** + **`internal/notify`**: Telegram notifier, a **separate process** from the game. It tails `app.jsonl` (via `journal.Tailer`) and reads `/proc` and `/sys` (`internal/hostinfo`). It never touches the serial port.
  - **Summaries** every 15 min: games, average and best score, today's totals, hits/misses/timeouts, hits per button, link health, a one-line status. A summary also flags a button that keeps lighting but never scores while the others do (a likely broken switch).
  - **Instant alerts**, only after a fault has lasted a while: app not running (20 s), two copies, app frozen (no `app_alive` for 15 s), box not connected (15 s), F1 test screen open (60 s), game not fullscreen on the external monitor (30 s), a button held for 30 s, laptop on battery (1 min), disk under 500 MB. Each sends a ✅ message when it clears.
  - **One-off events**, with a 10 min cooldown: box restarted, game failed to start, 5 or more damaged lines in a minute. Log records read as backlog at startup don't re-trigger them.
  - **Delivery:** a persistent outbox (`~/.local/state/fosmfrenzy/notify-outbox/<target>/`, one file per message, atomic rename, deleted only after a confirmed send).
    - Each destination has its own worker, with exponential backoff from 5 s to 5 min plus jitter. It honours Telegram's 429 `retry_after` and limits itself to about 1 message/s.
    - 4xx responses are permanent and the message moves to `failed/`.
    - More than 3 queued messages are sent as one "catching up" digest, with each message's original time.
    - Messages are dropped after 24 h; the queue is capped at 300 (summaries go first).
    - HTTP has no keep-alive, with a 20 s timeout: each attempt uses a fresh connection.
  - **State** (open alerts, last summary, today's totals, how far the log has been counted) lives in `notify-state.json`, so a restart neither re-alerts nor double-counts.
  - **Config:** `~/.config/fosmfrenzy/notify.json`, chmod 600 because it holds the token. Apprise-style `tgram://<bot-token>/<chat-id>` (Telegram Bot API, built in) or an Apprise API `http(s)://…/notify/<key>`. `$FOSM_NOTIFY_URLS` overrides it. See `deploy/notify.example.json`.
  - **Flags:** `-test`, `-dry-run`, `-summary-now`, `-every`. An optional systemd user unit is in `deploy/fosmnotify.service`.
  - **Configured** 2026-11-29 for bot `@upsilon_bot` → chat `-1002320886621` (delivery confirmed). The bot has an active webhook (used elsewhere), so `getUpdates` is unavailable; don't delete the webhook.

```bash
cd desktop
make build fosmctl   # bin/fosmfrenzy, bin/fosmctl
make run             # play
make test            # go vet + go test -race
make test-hw         # 5 s game against the real controller
make soak            # 3 h 30 min of automatic games, then fosmctl analyze
./bin/fosmfrenzy -port none -screenshot /tmp/x.png -screenshot-after 2s   # offline preview
```

`-port none` runs offline: use it for screenshots and previews so they don't disturb a live controller. Other flags: `-test` opens the test screen at start, `-soak 3h30m`, `-seconds N`, `-autostart`.

## Known limitations / next steps

- **Switches:** do TESTPLAN T3–T9 once the switch grounds are fixed. Then T10 fault injection and the T11 3.5 h soak.
- **Visual check:** the app's new UI (six coloured baubles, the F1 screen, the footer) still needs checking on a real screen.
- **Unplugging USB** power-cycles the board, so a game in progress is lost. The app recovers on its own.
- **Firmware owns the clock:** the app's countdown is display only.
- **Status line cost:** status formatting dominates `loop()` time (about 3 ms). If reaction times ever need to be exact to the millisecond, send numbers in hex or split the status line.
- No persistent high-score table yet. No music yet.
- **ElevenLabs key:** the MCP is configured at user scope with a restricted key. Generation works, but `user_read`, `models_read` and `voices_read` return 401.

## Prototype 1 history (Uno + W5100, HTTP)

Prototype 1 had an HTTP API on `192.168.1.50`, polled every 50 ms. The firmware needed two lingering listen sockets to avoid ~1 s SYN-retransmit stalls, and the W5100 wrote about 20 µs per byte over SPI, so a full `/events` reply stalled the loop for about 25 ms. One unexplained reboot was seen (2026-11-14, about 14:08). That firmware is in `history/`.
