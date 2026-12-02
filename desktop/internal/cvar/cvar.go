// Package cvar holds the app's file-backed settings.
package cvar

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Settings is the full catalog. Missing keys in the file keep defaults;
// unknown keys are ignored.
type Settings struct {
	// SerialPort is the controller's serial device, or "auto" to find the
	// first Arduino under /dev/serial/by-id.
	SerialPort string `json:"serial_port"`
	// GameSeconds is the length of one game.
	GameSeconds int `json:"game_seconds"`
	// MaxLit is the most lights lit at once, 1-5. It ramps up over the
	// game: with 3, thirds of the game allow 1, 2, then 3 lights.
	MaxLit int `json:"max_lit"`
	// Display picks the monitor: "auto" (the external monitor when there
	// is more than one, else the only one), a 0-based index, or part of a
	// monitor name.
	Display string `json:"display"`
	// Fullscreen is "auto" (fullscreen when on an external monitor), "on"
	// or "off".
	Fullscreen string `json:"fullscreen"`
	// SFXVolume is sound effect volume, 0 (off) to 100.
	SFXVolume int `json:"sfx_volume"`
	// MusicVolume is background music volume, 0 (off) to 100.
	MusicVolume int `json:"music_volume"`
	// FootSwitch is the USB foot switch that starts games: "auto" (any
	// foot switch or pedal under /dev/input/by-id), "off", or a device
	// path.
	FootSwitch string `json:"foot_switch"`
}

// Defaults returns the built-in settings.
func Defaults() Settings {
	return Settings{
		SerialPort:  "auto",
		GameSeconds: 30,
		MaxLit:      3,
		Display:     "auto",
		Fullscreen:  "auto",
		SFXVolume:   80,
		MusicVolume: 45,
		FootSwitch:  "auto",
	}
}

func (s *Settings) clamp() {
	d := Defaults()
	if s.SerialPort == "" {
		s.SerialPort = d.SerialPort
	}
	if s.FootSwitch == "" {
		s.FootSwitch = d.FootSwitch
	}
	if s.Display == "" {
		s.Display = d.Display
	}
	if s.Fullscreen != "on" && s.Fullscreen != "off" {
		s.Fullscreen = d.Fullscreen
	}
	// Firmware accepts 1-600 s.
	s.GameSeconds = clampInt(s.GameSeconds, 1, 600)
	s.SFXVolume = clampInt(s.SFXVolume, 0, 100)
	s.MusicVolume = clampInt(s.MusicVolume, 0, 100)
	if s.MaxLit == 0 {
		s.MaxLit = d.MaxLit // missing from an older settings file
	}
	// Firmware accepts 1-5 (one button always stays dark).
	s.MaxLit = clampInt(s.MaxLit, 1, 5)
}

func clampInt(v, lo, hi int) int {
	return max(lo, min(hi, v))
}

// Path is where settings live: <UserConfigDir>/fosmfrenzy/cvars.json, or
// ./cvars.json when the config dir is unavailable.
func Path() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "cvars.json"
	}
	return filepath.Join(dir, "fosmfrenzy", "cvars.json")
}

// Load reads settings from path, writing a defaults file if none exists so
// the user has something to edit.
func Load(path string) (Settings, error) {
	s := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, Save(path, s)
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return Defaults(), err
	}
	s.clamp()
	return s, nil
}

// Save writes settings as indented JSON.
func Save(path string, s Settings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
