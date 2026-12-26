package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
)

var userHeadID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func userHeadDir(c Config) string { return filepath.Join(c.DataDir, "nonplanar", "heads") }

type headBoxes []struct {
	Min [3]float64 `json:"min"`
	Max [3]float64 `json:"max"`
}

func readHeadBoxes(path string) headBoxes {
	var head struct {
		Boxes headBoxes `json:"boxes"`
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &head) != nil {
		return nil
	}
	return head.Boxes
}

func isMeasuredHead(c Config, id string) bool {
	if !userHeadID.MatchString(id) {
		return false
	}
	own := readHeadBoxes(filepath.Join(userHeadDir(c), id+".json"))
	if len(own) == 0 {
		return false
	}
	bundled, err := filepath.Glob(filepath.Join(c.Resources, "nonplanar", "heads", "*.json"))
	if err != nil || len(bundled) == 0 {
		return false
	}
	for _, path := range bundled {
		if slices.Equal(own, readHeadBoxes(path)) {
			return false
		}
	}
	return true
}

func (s *Server) listUserHeads(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(userHeadDir(s.cfg))
	out := []json.RawMessage{}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fail(w, 500, "userheads_internal", err.Error())
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(userHeadDir(s.cfg), e.Name())); err == nil && json.Valid(b) {
			out = append(out, b)
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) saveUserHead(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		fail(w, 413, "userheads_too_large", err.Error())
		return
	}
	var head struct {
		Schema string            `json:"schema"`
		ID     string            `json:"id"`
		Boxes  []json.RawMessage `json:"boxes"`
	}
	if json.Unmarshal(b, &head) != nil || head.Schema != "orca.head_envelope.v1" || len(head.Boxes) == 0 {
		fail(w, 400, "expected_orca_head_envelope")
		return
	}
	if !userHeadID.MatchString(head.ID) {
		fail(w, 400, "print_head_ids_only")
		return
	}
	s.userHeadsMu.Lock()
	defer s.userHeadsMu.Unlock()
	dir := userHeadDir(s.cfg)
	for _, existing := range []string{filepath.Join(s.cfg.Resources, "nonplanar", "heads", head.ID+".json"), filepath.Join(dir, head.ID+".json")} {
		if _, err := os.Stat(existing); err == nil {
			fail(w, 409, "print_head_profile_id")
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			fail(w, 500, "userheads_internal", err.Error())
			return
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(w, 500, "userheads_internal", err.Error())
		return
	}
	if err := durableWrite(filepath.Join(dir, head.ID+".json"), b); err != nil {
		fail(w, 500, "userheads_internal", err.Error())
		return
	}
	w.Write(b)
}

// userHeadsPrint changes whenever a saved print head is added, edited or removed.
func userHeadsPrint(c Config) string {
	sum := sha256.New()
	paths, _ := filepath.Glob(filepath.Join(userHeadDir(c), "*.json"))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		fmt.Fprintf(sum, "%q %d %v\n", filepath.Base(path), len(b), err != nil)
		sum.Write(b)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func copyUserHeads(c Config, datadir string) error {
	entries, err := os.ReadDir(userHeadDir(c))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	dst := filepath.Join(datadir, "nonplanar", "heads")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(userHeadDir(c), e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
