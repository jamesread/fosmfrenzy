package cvar

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadCreatesDefaultsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "cvars.json")
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s != Defaults() {
		t.Errorf("got %+v", s)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("defaults file not written: %v", err)
	}
}

func TestLoadMergesAndClamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cvars.json")
	os.WriteFile(path, []byte(`{"serial_port":"/dev/ttyACM1","arduino_url":"http://old","poll_ms":50,"game_seconds":9999,"unknown":1}`), 0o644)
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{SerialPort: "/dev/ttyACM1", GameSeconds: 600, MaxLit: 3, Display: "auto", Fullscreen: "auto", SFXVolume: Defaults().SFXVolume, MusicVolume: Defaults().MusicVolume, FootSwitch: "auto"}
	if s != want {
		t.Errorf("got %+v, want %+v", s, want)
	}
}
