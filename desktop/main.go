package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"runtime/pprof"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"fosmfrenzy/internal/cvar"
	"fosmfrenzy/internal/game"
	"fosmfrenzy/internal/journal"
)

func main() {
	var opt game.Options
	port := flag.String("port", "", `serial device, "auto", or "none" for offline (overrides serial_port in cvars.json)`)
	seconds := flag.Int("seconds", 0, "game length in seconds (overrides game_seconds in cvars.json)")
	flag.BoolVar(&opt.Santa, "santa", false, "send Santa's sleigh over straight away")
	flag.BoolVar(&opt.AutoStart, "autostart", false, "start a game immediately")
	display := flag.String("display", "", `monitor: "auto" (external if present), an index, or part of a name (overrides display in cvars.json)`)
	fullscreen := flag.String("fullscreen", "", `"auto" (fullscreen on an external monitor), "on" or "off" (overrides fullscreen in cvars.json)`)
	listDisplays := flag.Bool("list-displays", false, "print the monitors and exit")
	flag.BoolVar(&opt.TestMode, "test", false, "open the button box test screen (F1) at start")
	flag.BoolVar(&opt.Mock, "mock", false, "mock mode: a pretend button box that plays by itself (also F2 on the F1 test screen)")
	flag.DurationVar(&opt.Soak, "soak", 0, "play automatic back-to-back games for this long, then quit (e.g. 3h30m)")
	flag.StringVar(&opt.ShotPath, "screenshot", "", "save a PNG of the screen to this path, then quit")
	flag.DurationVar(&opt.ShotAfter, "screenshot-after", time.Second, "delay before -screenshot")
	mood := flag.Float64("mood", 2, "force snowman mood -1 (sad) .. 1 (happy) for previews")
	cpuProfile := flag.String("cpuprofile", "", "write a CPU profile to this file (for performance work)")
	flag.Parse()
	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			log.Fatal(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			log.Fatal(err)
		}
		defer pprof.StopCPUProfile()
	}
	if *mood >= -1 && *mood <= 1 {
		opt.Mood = mood
	}

	path := cvar.Path()
	settings, err := cvar.Load(path)
	if err != nil {
		log.Printf("settings %s: %v (using defaults)", path, err)
	}
	switch *port {
	case "":
	case "none":
		opt.Offline = true
	default:
		settings.SerialPort = *port
	}
	if *display != "" {
		settings.Display = *display
	}
	switch *fullscreen {
	case "on", "off", "auto":
		settings.Fullscreen = *fullscreen
	}
	if *listDisplays {
		for _, d := range game.DescribeMonitors() {
			fmt.Println(d)
		}
		return
	}
	if *seconds > 0 {
		settings.GameSeconds = min(*seconds, 600)
	}

	jl, err := journal.Open("app")
	if err != nil {
		log.Printf("debug log disabled: %v", err)
	} else {
		log.Printf("debug log: %s", jl.FilePath())
	}
	defer jl.Close()
	jl.Event("settings", settings)
	jl.Event("build", buildInfo())

	g, err := game.New(settings, opt, jl)
	if err != nil {
		jl.Error("fatal", err, nil)
		jl.Close()
		log.Fatal(err)
	}
	defer g.Close()

	ebiten.SetWindowTitle("FOSM Festive Frenzy")
	ebiten.SetWindowSize(game.ScreenW, game.ScreenH)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	// Keep running (and talking to the controller) when the window loses
	// focus, e.g. if someone clicks another window during the event.
	ebiten.SetRunnableOnUnfocused(true)
	// Closing the window is only honoured on the F1 test screen (Update).
	ebiten.SetWindowClosingHandled(true)

	if err := ebiten.RunGame(g); err != nil && err != ebiten.Termination {
		jl.Error("fatal", err, nil)
		log.Printf("game: %v", err)
	}
}
