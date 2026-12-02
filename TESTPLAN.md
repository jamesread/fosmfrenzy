# FOSM Festive Frenzy: prototype 2 test plan

**Install: Saturday 5 December.** On the day there is only time to unload, plug in one USB cable and go. **Testing ends on Friday 4 December at midnight.** After that, the game must run for about 3 hours with nobody able to fix it.

**There are no spare parts.** If the Arduino Mega, the MOSFET board or the expansion board fails or is damaged, the project is over. So the plan has two priorities:

1. **Find electrical faults early**, while there is still time to fix the wiring.
2. **Never put the irreplaceable boards at risk** while doing so. See *Protecting the boards* below.

After that, hardware and wiring changes come first (they need the frame), then firmware, while desktop app changes stay possible until Friday. Each day, the rate of change drops.

## Schedule and freeze points

| Day | Goal | Tests | Gate at the end of the day |
| --- | --- | --- | --- |
| **Sun 29 Nov** | Find electrical faults on the bench | T0, T1 ✅, fix the switch grounds, T3, T4, T5, T6, T2, `fosmctl wdt` | All six switches and lights proven on the bench |
| **Mon 30 Nov** | Finish the bench tests; first soak | T7, T8, T10 (hardware steps), N1 (notifications), **overnight soak #1** (T11) | Any noise or bounce found has a fix chosen: wiring, or a firmware filter (below) |
| **Tue 1 Dec** | Build the frame and wire it with final-length cables | Rerun T0, T3–T8 **in the frame** (re-routed cables are new wiring), **overnight soak #2** in the frame | Wiring complete |
| **Wed 2 Dec** | Real people and fault injection | T9 (real play), T10 (all steps) | **Firmware feature freeze at 23:59** |
| **Thu 3 Dec** | Dress rehearsal: set up exactly as on Saturday | T12 checklist end to end, **overnight soak #3** = the release soak | **Hardware freeze:** repairs only, no rewiring |
| **Fri 4 Dec** | Desktop app polish only | After each app change: `make test`, one real game, a 30 min soak | **Midnight: everything frozen.** Last run: T0, one game, `fosmctl analyze -since 1h` |
| **Sat 5 Dec** | Install | T12 "on the day" | |

### What may change when

| Change | Allowed until | Re-test after the change |
| --- | --- | --- |
| Wiring or electronics | Wed 2; repairs only on Thu 3 | T0, T3, T4, T5, T8, and an overnight soak |
| Firmware features | Wed 2 23:59 | `make test-hw`, T0, T3, T5, and an overnight soak |
| Firmware fixes (for a failing test only) | Thu 3 | As above, and bump `FW_VERSION` |
| Desktop app | Fri 4, until about 22:00 | `make test`, one real game, a 30 min soak |

**Every firmware upload must bump `FW_VERSION`** in `fosmfrenzy.ino`. `hello` reports it, and so does every log and `fosmctl analyze`, so you can always tell which build produced a result.

### Protecting the boards (there are no spares)

The Mega, the MOSFET board and the expansion board can't be replaced, so every test and every wiring change must avoid putting them at risk:

- **Power off before rewiring.** Unplug the USB *and* switch off the 12 V supply before moving any wire on the Arduino or the MOSFET board. `fosmctl check` reconnects by itself afterwards.
- **Keep 12 V away from the Arduino.** 12 V touching any Arduino pin destroys the Mega. Route and label the 12 V load wiring (supply → MOSFET `VIN`/`GND` → lights) apart from the 5 V control and switch wiring. Check the supply's polarity with a meter before its first connection in the frame.
- **Nothing loose underneath.** Mount the boards on standoffs on the wood, with no screws, offcuts or bare wire ends where they could short the boards' undersides.
- **Strain relief on every cable**, especially USB and the thick button wires. A tug must pull on a cable tie, not on a header, the USB socket or a screw terminal.
- **Static.** Touch the frame or the supply ground before handling the boards. Carry them in their bags.
- **Gentle tests only.** T2 (all lights on for 10 minutes) is the hardest the boards are pushed. Stop if anything gets hot. Short tests like `fosmctl wdt` are safe: they don't stress the hardware.
- **Transport.** Secure the boards so they can't move. On arrival, plug in the USB and check for the T0 chase before anything else.

### If a test finds noise or bounce: fixes that need no new parts

- **Wiring:** reroute switch wires away from the 12 V light wiring, twist each switch wire with its ground return, shorten runs, and re-terminate any loose spade connector.
- **Firmware filters** (changes allowed until Wed 2 Dec):
  - a longer debounce (30 ms now)
  - require a press to be stable for N ms before it counts
  - ignore a press that arrives within a few ms of a light switching (the crosstalk signature the analyzer looks for)

## Telegram notifications: `fosmnotify`

`fosmnotify` is a separate program from the game. It reads the game's log and the laptop's state, and never the serial port, so it can't affect play. It sends:

- **A summary every 15 minutes:** games played, scores, today's totals, hits per button, link health, the current status, and a warning about any button that lights but never scores. If summaries stop arriving, the laptop or the notifier is down.
- **Instant alerts** for faults someone on site can fix, each followed by ✅ when it clears:
  - the app isn't running, has frozen, or two copies are running
  - the button box isn't connected
  - the F1 screen was left open
  - the game isn't fullscreen on the external monitor
  - a button is stuck down
  - the laptop is on battery, or its disk is nearly full
  - the box restarted, a game failed to start, or there's a burst of damaged data

Messages queue on disk and are retried, so a flaky venue network delays them but doesn't lose them. After an outage, the backlog arrives as one "catching up" message.

**Setup (once):**

1. `cp desktop/deploy/notify.example.json ~/.config/fosmfrenzy/notify.json && chmod 600 ~/.config/fosmfrenzy/notify.json`
2. Put your bot's URL in it: `tgram://<bot-token>/<chat-id>`.
3. `cd desktop && make notify-test`. A test message must arrive.

**At the event:** run `./bin/fosmnotify` in its own terminal, or install `deploy/fosmnotify.service` as a user service so it restarts by itself. Run it during the soaks too, and the 15-minute summaries become the soak's progress reports.

**Test N1 (Mon 30, during soak #1):** with `fosmnotify` running, check that:
- unplugging the USB gives "Button box not connected" within about 15 s, and replugging gives ✅
- closing the app gives "Game app is not running", and starting it gives ✅
- turning the laptop's Wi-Fi off for 10 minutes, then on again, delivers everything held back as one catching-up message

## The live check board: `fosmctl check`

**Leave this running whenever you work on the hardware.** It redraws four times a second, and each line is one of these:

- `[  OK  ]`: fine.
- `[ WARN ]`: works, but needs attention.
- `[ FAIL ]`: broken.
- `[HUMAN ]`: waiting for you.
- `[ .... ]`: no reading yet.

It reconnects by itself, so you can unplug, rewire and replug without restarting it.

**At the event**, the game runs fullscreen on the external monitor and `fosmctl check` runs on the laptop screen. The two never fight over the serial port, because `check` has two modes:

- **Follow (read-only).** Whenever the game app is running, `check` never touches the port. It follows the app's live log instead: every serial line, plus a once-a-second heartbeat from the game loop. It adds a **Game app** section:
  - the app process (FAIL if it isn't running, or if two copies are)
  - the game loop heartbeat (FAIL if it stops: frozen app)
  - the display (WARN unless the game is fullscreen on the external monitor)
  - the current screen (WARN if the F1 test screen was left open)
  - the last game's result, with any lost events

  Buttons show debounced presses from the status line. Bounce detection, the spare pins and the light keys need direct mode, or the app's F1 screen.
- **Direct.** With no app running, `check` opens the port itself. If the app starts, `check` releases the port at once. After the app exits, it waits 5 s before taking the port, so a quick restart of the app always wins.

Use `fosmctl check -follow` on the event day: it never opens the port, even if the app is closed.

| Section | Checks |
| --- | --- |
| Host | Board on USB, USB autosuspend off, laptop on mains, ModemManager |
| Link | Port open (FAIL if the app holds it), heartbeat age, command round-trip time, damaged lines, disconnects |
| Controller | Firmware version, uptime and **restarts seen (with cause)**, rejected commands, dropped output, loop time, light outputs match what was asked for |
| Buttons | One line per switch. `HUMAN`: press it. `OK` after a clean press and release. `WARN` if it bounced. `FAIL` if it reads LOW for more than 10 s (stuck, shorted, or wired to NC) |
| Wiring | Spare pins D40, D41, D48 and D49 must stay HIGH. Any change is stray wiring or noise |
| Notifications | `fosmnotify` running (one copy, not `-dry-run`), `notify.json` valid and chmod 600, last delivery (WARN while retrying, or if nothing went out for a summary interval + 5 min), outbox (WARN if messages wait over 1 min, or Telegram refused any in the last day). **Never worse than WARN**: notifications can't stop the game. Read from fosmnotify's log and outbox only; check sends nothing to the network |

**Keys:**

| Key | Action |
| --- | --- |
| `c` | Chase |
| `a` | All lights on |
| `o` | All lights off |
| `1`–`6` | One light only |
| `y` | Confirm the lights look right |
| `r` | Reset counts, to start a fresh round after a change |
| `q` | Quit (lights off) |

**A typical loop:** make a change, press `r`, wiggle the cables and press every button, then look for anything that isn't green.

`fosmctl check -once 3s` prints one report and exits with status 1 if anything FAILs. Use it for a quick go/no-go, or paste its output into a chat.

## On-the-day fault card

Print this and tape it inside the frame.

| What you see | Meaning | Do this |
| --- | --- | --- |
| Lights **chase 1→6** continuously | The controller is powered but **the app is not talking to it** | Check the USB cable. Start the app. The chase stops within a second of the app connecting |
| **All lights dark**, app says "reconnecting…" | No USB connection or no power to the board | Replug the USB cable at both ends. Check the board's power LED. Restart the app |
| Lights chase but some stay dark | Those lights' 12 V, MOSFET channel or wiring | Check the 12 V supply and that button's light connector |
| App footer green "online" but a button never scores | That button's switch wiring | F1 → press the button: it should show PRESSED |
| "The button box restarted" | The controller rebooted (watchdog, power, USB) | Nothing; it recovers by itself. Keep the logs for later |

## How logging and analysis work

The app and `fosmctl` each keep an append-only JSONL log:

- `~/.local/state/fosmfrenzy/app.jsonl`
- `~/.local/state/fosmfrenzy/fosmctl.jsonl`

Each record has:

- a wall-clock timestamp (`ts`, nanoseconds)
- a monotonic offset (`mono_ms`)
- the program and pid
- the event type (`ev`)

What gets logged:

- **Every serial line in both directions:** `rx`, `tx`, `rx_bad` (damaged line), `rx_sync` (the expected partial line just after opening the port).
- **Link and game events:** `open`, `ready`, `connect`, `disconnect`, `reboot`, `replay`, `start_retry`, `start_failed`, `game_started`, `session`, `soak`, `test_cmd`, `leftover_test_mode`.

Logs rotate at 64 MB, keeping 5 old files.

To analyze them:

```bash
cd desktop
./bin/fosmctl analyze                   # everything in both logs
./bin/fosmctl analyze -since 30m        # just this test
./bin/fosmctl analyze -since 2026-12-13T09:00
```

The report lists findings (FAIL / WARN), then the link, controller, game and per-button tables. What the analyzer flags:

| Finding | What it usually means |
| --- | --- |
| *misses within 15 ms of a light switching* | Electrical crosstalk: switching a MOSFET or LED couples into the switch wiring |
| *misses within 250 ms of a hit on it* | Switch bounce, or a child pressing twice |
| *raw input edges but no presses* | Floating or noisy input (missing ground, broken wire) |
| *many raw edges per press* | Bouncy switch or noise on that line |
| *pressed continuously* for 5 s or more | Stuck switch, short to GND, or a wire on NC |
| *pin D4x (not a button) changed* | Miswiring onto a spare pin, or a pin picking up noise |
| *controller restarted* (`wdt`/`brownout`) | Firmware hang (watchdog) or a supply dip, e.g. when lights switch |
| *gaps between controller lines* | USB trouble, a laptop power-saving stall, or a firmware stall |
| *damaged lines* / *rejected command lines* | USB serial noise; the hex dump shows what arrived |
| *disconnects* | Cable, hub, USB autosuspend, or the board resetting |

The firmware also reports `D` lines every 5 s with raw edge and debounced press counts per button. A clean switch makes about 2 edges per press.

## T0: Power-on chase (every time it is plugged in)

Plug in the USB with the app closed. **All six lights chase 1→6.** That proves the board has booted, the 12 V supply is on, and every light and MOSFET channel works. Then start the app: the chase stops and the footer shows `online`. If the app goes quiet for 10 s (crashed, frozen, cable pulled while no game is running), the controller goes back to chasing.

**Pass:** the chase lights every button in order, and it stops when the app connects.

## Before testing

- [ ] Firmware is the current `fosmfrenzy.ino`: `fosmctl hello` shows `mega2560 6`.
- [ ] Build everything: `cd desktop && make build fosmctl`.
- [ ] Nothing else holds the port (Arduino IDE Serial Monitor, a second app).

## T1: Light mapping ✅ done 2026-11-29

`fosmctl chase` lights buttons 1→6 in physical order. The mapping is set in `LED_PINS` in the firmware. Buttons are numbered by position, bottom-left (1) to top-right (6): R G R G R G.

**Pass:** each `fosmctl led N on` lights physical button N only.

## T2: Light power and heat

`fosmctl leds on` for 10 minutes. Then touch-check the 12 V supply, the MOSFET board and the wiring, and run `fosmctl hello` (the boot id must not have changed).

**Pass:**
- all six lights stay steadily lit
- nothing gets more than warm
- no controller restart

## T3: Switch mapping (after the switch grounds are fixed)

Run `fosmctl inputs`, then press and release buttons 1→6 in order.

**Pass:**
- each press shows `D43, D45, D44, D42, D46, D47` labelled `button 1` … `button 6`, PRESSED then released
- no other pin changes

If the order is wrong, fix `BUTTON_PINS` in `fosmfrenzy.ino` and `ButtonPins` in `desktop/internal/arduino/protocol.go` (the only desktop copy), bump `FW_VERSION`, and re-upload.

## T4: Idle noise

`fosmctl inputs` for 10 minutes with nobody touching anything, with the lights first off and then all on (`fosmctl leds on` in another terminal is not possible while `inputs` runs; use the app's F1 screen: press A, then watch the counters).

**Pass:** zero changes on every pin.

## T5: Crosstalk

Run `fosmctl crosstalk 60`, hands off. It switches every light on and off, singly and all together, and watches all ten input pins after each switch.

**Pass:** `PASS`. Any `FAULT` names the pin and the switching that caused it.

## T6: Switch quality

In the app's F1 screen, or with `fosmctl inputs`, press each button 20 times: some slow, some fast, some hard slaps. Then run `fosmctl analyze -since 10m`.

**Pass:**
- each button's `edges` is about 2 × `presses`
- no "bouncy" finding
- every press registered

## T7: Simultaneous and held presses

Press two or three buttons at once, then hold one down for 10 s, in the F1 screen.

**Pass:**
- every held button shows PRESSED
- releasing clears it
- the analyzer's *stuck* finding appears only for the deliberate 10 s hold

## T8: Cable wiggle

Run `fosmctl inputs`, then wiggle each button's cable and connector in turn, and also the MOSFET board connectors with the lights on.

**Pass:**
- no input changes without a press
- lights don't flicker
- no restart

## T9: Real play

Play at least 10 full 30 s games in the app, including frantic slapping, wrong-button presses and pressing two buttons together. Then run `fosmctl analyze -since 1h`.

**Pass:**
- no crosstalk findings
- bounce findings only where someone really double-pressed
- 0 lost events
- 0 restarts
- 0 failed starts

## T10: Fault injection

Run each step mid-game; after each, the system must recover on its own.

| Step | Expected |
| --- | --- |
| Kill the app (`pkill fosmfrenzy`) mid-game and start it again | The game finished on the controller; the app reconnects **without** resetting the board (same boot id) |
| Unplug the USB for 5 s, then plug it back in | Footer shows "reconnecting…", then online again. The board restarted (USB powers it), so the app shows "The button box restarted" and is back on the title screen |
| Switch off the 12 V light supply mid-game, then on again | Controller keeps running (no restart); the lights come back |
| `fosmctl send 'garbage line'` and `fosmctl send` with an 80-character line | Rejected with an error; `rx errors` goes up; nothing else changes |
| `fosmctl wdt` (with the app closed) | "rebooted after ~1 s, reset cause …". Proves the watchdog recovers a hung loop and that the bootloader copes with it |

## T11: Soak, at least 3 h 30 min

```bash
cd desktop && make soak        # = ./bin/fosmfrenzy -soak 3h30m, then fosmctl analyze
```

The app plays automatic back-to-back 30 s games. Unpressed lights count as timeouts. It logs its memory use every 5 minutes. Keep the laptop on mains power with the lid open and sleep disabled, exactly as for the event.

**Pass:**
- 0 controller restarts
- 0 failed starts
- 0 lost events
- no disconnects
- no heartbeat gaps
- flat app memory

## T12: Event-day checklist

- [ ] The laptop never sleeps (lid close does nothing, no screen lock), and it's on mains.
- [ ] USB autosuspend is off for the board. Optional udev rule: `ACTION=="add", SUBSYSTEM=="usb", ATTR{idVendor}=="2341", ATTR{power/control}="on"`.
- [ ] The Arduino IDE is closed (the Serial Monitor takes the port).
- [ ] With the app closed: `fosmctl check -once 3s` has no FAIL (and no WARN except ModemManager).
- [ ] Plug in the external monitor first, then `make run`. The game opens fullscreen on the external monitor, or moves there within 3 s if the monitor is plugged in later. `./bin/fosmfrenzy -list-displays` shows what it sees.
- [ ] The footer shows `online`, and F1 then C chases all six lights (F1 again to close).
- [ ] `./bin/fosmnotify` running in tmux (or the user service), its first summary arrives on your phone, and the Notifications lines in `fosmctl check` are OK.
- [ ] On the laptop screen: `./bin/fosmctl check -follow`. Everything green except the HUMAN lines; then press each button once.
- [ ] Play one game.
- [ ] After the event, keep the logs: `fosmctl analyze` gives the post-mortem.

## Results

| Date | Test | Result | Notes |
| --- | --- | --- | --- |
| 2026-11-29 | T1 light mapping | PASS | Lights were plugged in out of order; remapped in firmware |
| 2026-11-29 | T5 crosstalk (5 s trial) | PASS | Not meaningful yet: switch grounds not connected |
| 2026-11-29 | T3 switch mapping | PASS | All six were wired to NC; moved to NO. Mapped from the presses in the log (4,5,6 then 1,2,3 → D42, D45, D47, D43, D46, D44). Firmware p2-20261129d. Confirmed in `fosmctl check`: buttons 1→6 turn lines 1→6 OK |
| 2026-11-29 | T0 boot chase / host-lost fallback | PASS (bench, via status) | Firmware p2-20261129c; not yet seen by eye |
| 2026-11-29 | T5 crosstalk (grounds connected) | PASS | 20 s default run (not 60), 308 light switches, 0 input changes on D40–D49. Repeat at 60 s in the frame (Tue) |
| 2026-11-29 | T7 held presses (sequential, partial) | PASS | Buttons 1→6 each held 11–16 s: exactly one press edge and one release edge each, no bounce, spare pins quiet. Simultaneous presses not yet tried |
| 2026-11-29 | T10 watchdog (`fosmctl wdt`) | PASS | Rebooted 2.05 s after the hang (1 s watchdog + bootloader), new boot id, no boot loop. Reset cause reads `unknown` (the bootloader clears MCUSR) |
| 2026-11-29 | T5 crosstalk 60 s | PASS | 924 light switches; 0 input changes, and the firmware's raw edge counters stayed at 0 on all six switches (so not even sub-5 ms spikes) |
| 2026-11-29 | T6 switch quality (partial) | PASS, with a finding | Switches bounce about 7–9 raw edges per press, all absorbed by the 30 ms debounce. Normal presses: debounced count = sampled count on all six. Rapid tapping (button 2 at about 6.5/s): 50 of 52 counted on button 2 and 26 of 28 on button 1. The lost ones were taps shorter than about 35 ms including bounce. See the debounce note |
| 2026-11-29 | Move to production board | PASS (presses); chase to confirm | Buttons 2 and 5 swapped places (now R G R G R G, numbered BL 1 → TR 6). Firmware p2-20261129e swaps their light and switch pins. T3 presses confirmed by the user in `fosmctl check`. T0 chase by position still to confirm by eye |
| 2026-11-29 | Multiple lights (p2-20261129g) | PASS | Up to `max_lit` (3) lit at once, ramping 1 → 2 → 3 by thirds. Hands-off 30 s game peaked at 1, 2, 3 lit per third. Played game 21:40 with the countdown and 60 fps app: score 43, 9 misses, 11 timeouts, average reaction 578 ms, no lost events |
| | | | |
