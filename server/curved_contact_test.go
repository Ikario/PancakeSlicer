package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/OrcaSlicer/OrcaSlicer/server/resolve"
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

func TestWaveRimProblem(t *testing.T) {
	for _, c := range []struct {
		spiral, waves, height, tolerance any
		unmeasured, refused              bool
	}{
		{"1", "8", "4", nil, true, true},
		{true, 8.0, nil, nil, true, true},
		{"1", "8", "4", "1", false, false},
		{"1", "8", "4", "2", false, true},
		{"0", "8", "4", "2", true, false},
		{"1", "0", "4", "2", true, false},
		{"1", "8", "0", "2", true, false},
		{nil, nil, nil, nil, true, false},
	} {
		config := map[string]any{"spiral_mode": c.spiral, "vase_rim_waves": c.waves, "nonplanar_collision_tolerance": c.tolerance}
		if c.height != nil {
			config["vase_rim_height"] = c.height
		}
		if got := waveRimProblem(config, c.unmeasured); (got != nil) != c.refused {
			t.Errorf("%v: refused = %v", c, got != nil)
		}
	}
}

func TestReadGcodeCurved(t *testing.T) {
	const verified, unfinished = "; nonplanar_grazes = 6                   \n", "; nonplanar_grazes = 13849203847562910384\n"
	const curved, wave = "; nonplanar_clearance_mode = smooth_morph\n", "; nonplanar_clearance_mode = off\n; nonplanar_wave = whole A=2 λ=20\n"
	const clear, hits = "; nonplanar_hits = 0                   \n", "; nonplanar_hits = 41476               \n"
	const rim = "; nonplanar_clearance_mode = off\n; spiral_mode = 1\n; vase_rim_waves = 8\n"
	const lift = "; change_filament_gcode = G1 Z{z_after_toolchange + 0.4} F600\n"
	for _, c := range []struct {
		text, refusal string
		tools         int
	}{
		{curved + verified + clear, "", 1},
		{curved + verified + clear + "; nonplanar_collision_tolerance = 1\n", "", 1},
		{curved + verified + clear + "; nonplanar_collision_tolerance = 1.5\n", "box_curved_contact", 1},
		{curved + verified + hits, "box_curved_hits", 1},
		{curved, "", 1},
		{curved + unfinished + clear, "box_curved_hits", 1},
		{wave + verified + clear, "", 1},
		{wave + verified + hits, "box_curved_hits", 1},
		{wave, "box_curved_hits", 1},
		{wave + verified + clear + "; nonplanar_collision_tolerance = 2\n", "box_curved_contact", 1},
		{wave + verified + clear, "box_curved_lift", 2},
		{wave + verified + clear + lift, "", 2},
		{"; nonplanar_clearance_mode = off\n" + verified + hits, "box_curved_hits", 1},
		{"; nonplanar_clearance_mode = off\n; nonplanar_collision_tolerance = 3\n", "", 2},
		{rim + "; vase_rim_height = 4\n", "", 1},
		{rim + "; vase_rim_height = 4\n; nonplanar_collision_tolerance = 3\n", "box_curved_contact", 1},
		{rim + "; vase_rim_height = 4\n", "box_curved_lift", 2},
		{rim + "; vase_rim_height = 0\n; nonplanar_collision_tolerance = 3\n", "", 2},
		{"", "", 1},
	} {
		text := "START_PRINT EXTRUDER_TEMP=220 CHAMBER_TEMP=0\nT0\n" + c.text + "; filament used [mm] = 10"
		if c.tools == 2 {
			text = "T1\n" + text + ", 10"
		}
		path := filepath.Join(t.TempDir(), "a.gcode")
		if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := readGcodeFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if f := boxFileRefusal("K2", true, &BoxStatus{Mapping: true}, file); f != nil {
			got = f.Code
		}
		if got != c.refusal {
			t.Errorf("%q with %d tools: refused with %q, want %q", c.text, c.tools, got, c.refusal)
		}
	}
}

func TestClearanceUsesSavedHead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in engine is a shell script")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "engine")
	script := "#!/bin/sh\n[ \"$5\" = --datadir ] && [ -f \"$6/nonplanar/heads/mine.json\" ] && echo clearance_hit_moves 0 || echo clearance_hit_moves 7\n"
	c := Config{Options: &cachedResponse{}, Tool: tool, Resources: filepath.Join(dir, "resources"), DataDir: filepath.Join(dir, "data")}
	if err := os.WriteFile(tool, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(userHeadDir(c), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userHeadDir(c), "mine.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for head, checked := range map[string]bool{"mine": true, "deleted": false} {
		j := &Job{Dir: t.TempDir(), changed: make(chan struct{})}
		path := j.OutputPath("gcode")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("; nonplanar_head = "+head+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if v := j.morphClearance(c); v.Checked != checked || v.Hits != 0 {
			t.Errorf("head %s: checked %v with %d hits, want checked %v with none", head, v.Checked, v.Hits, checked)
		}
	}
}

func TestClearanceFollowsEditedHead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in engine is a shell script")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "engine")
	script := "#!/bin/sh\necho clearance_hit_moves $(cat \"$6/nonplanar/heads/mine.json\")\necho run >> " + filepath.Join(dir, "runs") + "\n"
	c := Config{Options: &cachedResponse{}, Tool: tool, Resources: filepath.Join(dir, "resources"), DataDir: filepath.Join(dir, "data")}
	j := &Job{Dir: t.TempDir(), changed: make(chan struct{})}
	for path, text := range map[string]string{tool: script, j.OutputPath("gcode"): "; nonplanar_head = mine\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(userHeadDir(c), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		head string
		hits int
	}{{"0", 0}, {"0", 0}, {"7", 7}, {"0", 0}} {
		if err := os.WriteFile(filepath.Join(userHeadDir(c), "mine.json"), []byte(step.head), 0o600); err != nil {
			t.Fatal(err)
		}
		if v := j.morphClearance(c); !v.Checked || v.Hits != step.hits {
			t.Errorf("head %s: checked %v with %d hits", step.head, v.Checked, v.Hits)
		}
	}
	if runs, _ := os.ReadFile(filepath.Join(dir, "runs")); len(runs) != 3*len("run\n") {
		t.Errorf("the engine ran %d times, want 3", len(runs)/len("run\n"))
	}
}

func TestStartWithoutSlots(t *testing.T) {
	for _, box := range []*BoxStatus{nil, {}} {
		if f := boxFileRefusal("K2", true, box, nil); f == nil || f.Code != "box_missing" {
			t.Errorf("K2 Plus without slots: %v, want box_missing", f)
		}
		if f := boxFileRefusal("Klipper", false, box, nil); f != nil {
			t.Errorf("other printer without slots: refused with %q", f.Code)
		}
	}
}

func TestCurvedFileForAnotherHead(t *testing.T) {
	catalog := &resolve.Catalog{OwnHead: func(id string) bool { return id == "new" || id == "old" }}
	for _, c := range []struct {
		selected, file string
		current        bool
	}{{"new", "new", true}, {"new", "old", false}, {"stock", "stock", false}, {"new", "", false}, {"", "", false}, {"", "old", false}} {
		printer := &resolve.Printer{Model: resolve.K2Plus, Machine: map[string]json.RawMessage{}}
		if c.selected != "" {
			printer.Machine["nonplanar_head"], _ = json.Marshal(c.selected)
		}
		if got := currentHead(catalog, printer, c.file); got != c.current {
			t.Errorf("printer uses %q, file made for %q: current = %v", c.selected, c.file, got)
		}
	}
	if f := boxFileRefusal("K2", true, &BoxStatus{Mapping: true}, &gcodeFile{Curved: true, OtherHead: true, Contact: true}); f == nil || f.Code != "box_curved_head" {
		t.Errorf("curved file for another head: %v, want box_curved_head", f)
	}
}
