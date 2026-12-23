package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCurvedContactProblem(t *testing.T) {
	for _, c := range []struct {
		mode, wave, tolerance any
		refused               bool
	}{
		{"nonplanar_top", "off", nil, false},
		{"nonplanar_top", "off", "1", false},
		{"nonplanar_top", "off", "0.5", false},
		{"nonplanar_top", "off", "1.1", true},
		{"nonplanar_top", "off", 2.0, true},
		{"off", "whole", "3", true},
		{"nonplanar_top", nil, "bad", true},
		{"off", "off", "3", false},
		{nil, nil, "3", false},
	} {
		got := curvedContactProblem(map[string]any{"nonplanar_mode": c.mode, "nonplanar_wave": c.wave, "nonplanar_collision_tolerance": c.tolerance})
		if (got != nil) != c.refused {
			t.Errorf("%v: refused = %v", c, got != nil)
		}
	}
}

func TestReadGcodeContactTolerance(t *testing.T) {
	for text, deep := range map[string]bool{
		"; nonplanar_clearance_mode = smooth_morph\n; nonplanar_collision_tolerance = 1\n":   false,
		"; nonplanar_clearance_mode = smooth_morph\n; nonplanar_collision_tolerance = 1.5\n": true,
		"; nonplanar_clearance_mode = off\n; nonplanar_collision_tolerance = 3\n":            false,
		"; nonplanar_collision_tolerance = 3\n":                                              false,
	} {
		path := filepath.Join(t.TempDir(), "a.gcode")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := readGcodeFile(path)
		if err != nil || file.DeepTouch != deep {
			t.Errorf("%q: deep = %v, err = %v", text, file.DeepTouch, err)
		}
	}
}
