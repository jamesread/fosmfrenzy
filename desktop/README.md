# FOSM Festive Frenzy

A Christmas reaction game for illuminated arcade buttons, made for young players. The buttons light up at random;
hit a button while it is lit to score a point. Pressing a button that is not lit
scores nothing. You have 30 seconds.

This is the Linux desktop app. The game itself (lights, timing, scoring) runs on
the Arduino controller in the parent directory; the app starts games and shows
the countdown, score and results.

## Run

```bash
make run
```

Plug the button box in by USB. The app finds it automatically
(`/dev/serial/by-id/*Arduino*`), reconnects on its own if the cable is pulled,
and the footer shows whether the controller is online.

## Controls

| Key | Action |
| --- | --- |
| Foot switch, Space / Enter, or click START | Start a game after the "On your marks… Get set!" countdown (ESC during the countdown cancels) |
| Esc during a game | End the game early (it doesn't count towards today's stats) |
| F1 (not during a game) | Button box test screen: 1-6 toggle a light, A all on, O all off, C chase, F2 mock mode |
| Esc on the F1 test screen | Quit the game. This is the only way to quit: ESC elsewhere and closing the window are ignored (Ctrl+C in the terminal still works) |

**Foot switch:** a USB foot switch (e.g. the PCsensor FootSwitch, which
types F8) starts games so staff needn't touch the laptop. The app reads it
straight from `/dev/input`, so it works whatever window has focus (the user
must be in the `input` group). Presses only start a game from the title or
results screen: mid-game, during the countdown and in the 2 s after a game
ends they are ignored. The footer warns if it is unplugged, the F1 test
screen shows it light up when pressed, and `fosmctl check` lists it. If it
can't be read directly, F8 in the game window still works. Setting:
`foot_switch` (`auto`, `off`, or a `/dev/input/...` path).

Today's stats (the footer marquee) count only real games that run their
full time: not games ended with ESC, mock mode games or soak games.

Before the event, run `./bin/fosmctl check`: its Host section fails if the
screen will blank, power off, lock or sleep when nobody touches the
keyboard (the arcade buttons don't count as activity). To turn the X ones
off until the next login: `xset s off -dpms`. To make that stick, add
`exec --no-startup-id xset s off -dpms` to `~/.config/i3/config`.

## Settings

Settings live in `~/.config/fosmfrenzy/cvars.json` (created on first run):

```json
{
  "serial_port": "auto",
  "game_seconds": 30,
  "max_lit": 3,
  "sfx_volume": 80,
  "music_volume": 45,
  "foot_switch": "auto",
  "display": "auto",
  "fullscreen": "auto"
}
```

`max_lit` (1–5) is the most buttons lit at once. It ramps up over a game:
with 3, the first third has one light at a time, the middle third two, and
the last third three.

With `display` and `fullscreen` on `auto`, the game goes fullscreen on the
external monitor when one is connected (even one plugged in later), and runs
in a window on a single screen. `-list-displays` shows the monitors.

Command-line overrides: `-port /dev/ttyACM0` (or `none` to run without the
button box), `-seconds 10`, `-display 1` (or part of a monitor name),
`-fullscreen on|off|auto`.

**Mock mode:** on the F1 test screen, press F2 to swap the button box for
a pretend one that plays games by itself (lights, hits, misses, timeouts),
so the sounds, music and screens can be tried without pressing buttons or
even plugging the box in (`-port none`). The footer shows MOCK MODE in gold
while it is on; F1 then F2 turns it off. Mock games don't count towards
today's stats, and mock mode is never saved: a restart always talks to
the real box. `-mock` starts in mock mode.

At the event, run `./bin/fosmctl check -follow` on the laptop screen: a live
status board that follows the game's log without touching the serial port.

## The snowman

Watch the snowman! He starts with a straight face, gets sad if you keep missing
without scoring, and smiles more with every point you score, up to his biggest
grin at 15 points.

## Look out for…

…a special visitor flying across the night sky every now and then. 🎅

## Sounds

A jingly sparkle chime plays when you score, and a soft cartoon "boing" plays
when you press while the button is dark. Set `sfx_volume` to `0` to mute.

Press START and a voice calls "On your marks…", "Get set!", then "GO!" as
the first light comes on. Over the last three seconds it counts "3, 2, 1"
(the numbers flash either side of your score), then "All done!" bursts onto
the screen before your score is read out.

Music: a calm loop plays on the title screen and fades out over the
countdown. The gameplay track starts on "GO!": quiet for the first third,
then building as the lights speed up, peaking just before the end. It is
timed for a 30 s game; longer games loop its build and peak. The title music
comes back after the score is read out. Set `music_volume` to `0` to turn
music off. All voices and music were made with ElevenLabs.

## Results

After the timer runs out you get your final score, missed presses, lights you
missed, accuracy, and average/best reaction time.

## Development

```bash
make test      # go vet + unit tests (race detector)
make test-hw   # play a 5 s game against the real controller
make soak      # 3 h 30 min of automatic games, then a log report
./bin/fosmfrenzy -port none -screenshot shot.png -screenshot-after 3s
```

`bin/fosmctl` tests the hardware from a terminal (`fosmctl chase`,
`fosmctl inputs`, `fosmctl crosstalk`, `fosmctl analyze`; run it with no
arguments for the full list). Both programs keep debug logs in
`~/.local/state/fosmfrenzy/`. See `../TESTPLAN.md` and `../AGENTS.md`.
