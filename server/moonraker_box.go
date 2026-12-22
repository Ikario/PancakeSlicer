package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const boxSlotsPerUnit = 4
const boxExternalTray = 255
const boxMaxSoak = 240

const moonrakerBoxQuery = "box&print_control&gcode_macro%20_START_PRINT_VARS=heat_soak,soak_once"

type BoxStatus struct {
	Mapping bool          `json:"mapping"`
	Ready   bool          `json:"ready"`
	Options []PrintOption `json:"options,omitempty"`
	Soak    *int          `json:"soak_once,omitempty"`
}

type PrintOption struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Section    string `json:"section,omitempty"`
	Hint       string `json:"hint,omitempty"`
	ValueLabel string `json:"value_label,omitempty"`
	Type       string `json:"type"`
	Optional   bool   `json:"optional,omitempty"`
	Min        int    `json:"min"`
	Max        int    `json:"max"`
	Step       int    `json:"step"`
	Default    int    `json:"default"`
}

type moonrakerBox struct {
	APIVersion     *int `json:"api_version"`
	APIRevision    *int `json:"api_revision"`
	MappingVersion *int `json:"print_mapping_version"`
	DataReady      bool `json:"data_ready"`
	DriverReady    bool `json:"driver_ready"`
	LoadedSlot     *int `json:"loaded_slot"`
	Slots          []struct {
		Index    *int            `json:"index"`
		Present  bool            `json:"present"`
		Loaded   bool            `json:"loaded"`
		External bool            `json:"external"`
		Material string          `json:"material"`
		Color    string          `json:"color"`
		Brand    string          `json:"brand"`
		Name     string          `json:"name"`
		Spool    json.RawMessage `json:"spoolman_id"`
		Percent  *float64        `json:"rfid_percent"`
	} `json:"slots"`
}

type moonrakerBoxObjects struct {
	Box     json.RawMessage `json:"box"`
	Control json.RawMessage `json:"print_control"`
	Vars    struct {
		HeatSoak *float64 `json:"heat_soak"`
		SoakOnce *float64 `json:"soak_once"`
	} `json:"gcode_macro _START_PRINT_VARS"`
}

func intIs(v *int, want int) bool { return v != nil && *v == want }

func readBox(o moonrakerBoxObjects) (*BoxStatus, []AMSTray, error) {
	out := &BoxStatus{Options: readPrintOptions(o.Control)}
	if v := o.Vars; len(out.Options) == 0 && v.SoakOnce != nil && v.HeatSoak != nil && *v.HeatSoak >= 0 && *v.HeatSoak <= boxMaxSoak {
		out.Soak = ptr(int(math.Round(*v.HeatSoak)))
	}
	var present map[string]json.RawMessage
	json.Unmarshal(o.Box, &present)
	if len(present) == 0 {
		if len(out.Options) == 0 && out.Soak == nil {
			return nil, nil, nil
		}
		return out, nil, nil
	}
	var box moonrakerBox
	if err := json.Unmarshal(o.Box, &box); err != nil {
		return nil, nil, errors.New("The printer reported its filament slots in a format PancakeSlicer doesn't know.")
	}
	out.Mapping = intIs(box.MappingVersion, 1) || intIs(box.APIVersion, 1) && box.APIRevision != nil && *box.APIRevision >= 2
	if !out.Mapping && !intIs(box.APIVersion, 1) {
		return out, nil, nil
	}
	if !box.DataReady || !box.DriverReady {
		return out, nil, nil
	}
	trays, seen, last := []AMSTray{}, map[int]bool{}, -1
	externals := 0
	for _, s := range box.Slots {
		if s.Index == nil || *s.Index < 0 || seen[*s.Index] {
			return nil, nil, errors.New("The printer reported its filament slots in a format PancakeSlicer doesn't know.")
		}
		seen[*s.Index] = true
		t := AMSTray{Kind: "cfs", ID: *s.Index, AMS: *s.Index / boxSlotsPerUnit, Slot: *s.Index % boxSlotsPerUnit, Active: s.Loaded, boxSlot: *s.Index}
		if s.External {
			externals++
			t.Kind, t.ID, t.AMS, t.Slot = "external", boxExternalTray, boxExternalTray, 0
		} else {
			last = max(last, *s.Index)
		}
		if s.Present || s.External {
			t.Present, t.Type, t.Color, t.Name = true, strings.TrimSpace(s.Material), boxColour(s.Color), boxName(s.Brand, s.Name)
			if id := strings.Trim(string(s.Spool), `"`); id != "" && id != "null" {
				t.Spool = "spoolman:" + id
			}
			if s.Percent != nil && !s.External {
				t.Remaining = ptr(int(math.Round(*s.Percent)))
			}
		}
		trays = append(trays, t)
	}
	if externals > 1 || len(trays) == 0 {
		return nil, nil, errors.New("The printer reported its filament slots in a format PancakeSlicer doesn't know.")
	}
	slices.SortFunc(trays, func(a, b AMSTray) int { return a.boxSlot - b.boxSlot })
	out.Ready = true
	return out, trays, nil
}

func boxColour(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 && len(s) != 8 {
		return ""
	}
	if _, err := strconv.ParseUint(s, 16, 64); err != nil {
		return ""
	}
	return "#" + strings.ToUpper(s[:6])
}

func boxName(brand, name string) string {
	brand, name = strings.TrimSpace(brand), strings.TrimSpace(name)
	if name == "" || brand == "" || strings.HasPrefix(strings.ToLower(name), strings.ToLower(brand)) {
		return name
	}
	return brand + " " + name
}

var printOptionID = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func readPrintOptions(raw json.RawMessage) []PrintOption {
	var control struct {
		Version *float64                     `json:"version"`
		Options []map[string]json.RawMessage `json:"options"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &control) != nil || control.Version == nil {
		return nil
	}
	var out []PrintOption
	for _, o := range control.Options {
		text := func(key string) string { return stringValue(o[key]) }
		flag := func(key string) bool { return string(o[key]) == "true" }
		whole := func(key string, fallback int) int {
			var v *float64
			if json.Unmarshal(o[key], &v) != nil || v == nil {
				return fallback
			}
			return int(math.Round(math.Max(-1e5, math.Min(1e5, *v))))
		}
		p := PrintOption{ID: text("id"), Label: text("label"), Section: text("section"), Hint: text("hint"), ValueLabel: text("value_label"), Type: text("type")}
		if !printOptionID.MatchString(p.ID) || p.Label == "" {
			continue
		}
		switch p.Type {
		case "switch":
			p.Max, p.Step = 1, 1
			if flag("default") {
				p.Default = 1
			}
		case "minutes":
			p.Optional = flag("optional")
			p.Max = max(1, whole("max", boxMaxSoak))
			p.Min = min(max(whole("min", 0), 0), p.Max)
			p.Step = max(1, whole("step", 5))
			p.Default = min(max(whole("default", p.Min), p.Min), p.Max)
		default:
			continue
		}
		out = append(out, p)
	}
	return out
}

func fetchBox(ctx context.Context, h *hostSession, base *url.URL) (*BoxStatus, []AMSTray, error) {
	var q struct {
		Result struct {
			Status moonrakerBoxObjects `json:"status"`
		} `json:"result"`
	}
	code, err := h.call(ctx, "GET", base.JoinPath("/printer/objects/query").String()+"?"+moonrakerBoxQuery, nil, &q)
	if code == http.StatusNotFound || code == http.StatusNotImplemented {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return readBox(q.Result.Status)
}

func (s *Server) boxAtPrinter(ctx context.Context, p *PrinterConfig) (*BoxStatus, []AMSTray, error) {
	secret, err := p.secret()
	if err != nil {
		return nil, nil, err
	}
	h, base, err := httpSession(ctx, p, secret)
	if err != nil {
		return nil, nil, err
	}
	return fetchBox(ctx, h, base)
}

type gcodeFilament struct {
	Tool        int
	Type, Color string
}

var gcodeFooterField = regexp.MustCompile(`(?m)^;[ \t]*(filament used \[mm\]|filament_colour|filament_type)[ \t]*=[ \t]*([^\r\n]*)`)

func readGcodeFilaments(path string) ([]gcodeFilament, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const limit = 1 << 20
	at := max(0, st.Size()-limit)
	footer, err := io.ReadAll(io.NewSectionReader(f, at, limit))
	if err != nil {
		return nil, err
	}
	if at > 0 {
		_, footer, _ = bytes.Cut(footer, []byte("\n"))
	}
	fields := map[string]string{}
	for _, m := range gcodeFooterField.FindAllSubmatch(footer, -1) {
		fields[string(m[1])] = string(m[2])
	}
	list := func(key string, i int) string {
		values := strings.Split(fields[key], ";")
		if i >= len(values) {
			return ""
		}
		return strings.Trim(strings.TrimSpace(values[i]), `"`)
	}
	var out []gcodeFilament
	for i, text := range strings.Split(fields["filament used [mm]"], ",") {
		length, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || length < 0 || math.IsNaN(length) || math.IsInf(length, 0) || i > 255 {
			return nil, nil
		}
		if length > 0 {
			out = append(out, gcodeFilament{Tool: i, Type: list("filament_type", i), Color: list("filament_colour", i)})
		}
	}
	return out, nil
}

type boxStart struct {
	Unused  bool
	Map     map[int]int
	Options map[string]int
	Soak    *int
}

func (b *boxStart) empty() bool {
	return b == nil || b.Map == nil && len(b.Options) == 0 && b.Soak == nil
}

func (b *boxStart) command(quoted string) string {
	line := "SDCARD_PRINT_FILE FILENAME=" + quoted
	if b.Map != nil {
		pairs := make([]string, 0, len(b.Map))
		for _, tool := range orderedKeys(b.Map) {
			pairs = append(pairs, fmt.Sprintf("%d:%d", tool, b.Map[tool]))
		}
		line = "BOX_PRINT_START FILENAME=" + quoted + ` MAP="` + strings.Join(pairs, ",") + `"`
	}
	if len(b.Options) > 0 {
		options := "PRINT_OPTIONS"
		for _, id := range orderedKeys(b.Options) {
			options += fmt.Sprintf(" %s=%d", strings.ToUpper(id), b.Options[id])
		}
		line = options + "\n" + line
	}
	if b.Soak != nil {
		line += fmt.Sprintf("\nSET_GCODE_VARIABLE MACRO=_START_PRINT_VARS VARIABLE=soak_once VALUE=%d", *b.Soak)
	}
	return line
}

func orderedKeys[K int | string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func checkPrintOptions(box *BoxStatus, chosen map[string]int, soak *int) (map[string]int, *int, error) {
	if len(chosen) == 0 && soak == nil {
		return nil, nil, nil
	}
	if box == nil {
		return nil, nil, errors.New("this printer doesn't offer print options")
	}
	out := map[string]int{}
	for id, value := range chosen {
		at := slices.IndexFunc(box.Options, func(o PrintOption) bool { return o.ID == id })
		if at < 0 {
			return nil, nil, fmt.Errorf("the printer doesn't offer the option %q", id)
		}
		o := box.Options[at]
		if value < o.Min || value > o.Max {
			return nil, nil, fmt.Errorf("%s must be between %d and %d", o.Label, o.Min, o.Max)
		}
		if value != o.Default || o.Optional {
			out[id] = value
		}
	}
	if soak != nil && (box.Soak == nil || *soak < 0 || *soak > boxMaxSoak) {
		return nil, nil, fmt.Errorf("the printer can't take a one-time heat soak of %d minutes", *soak)
	}
	if soak != nil && *soak == *box.Soak {
		soak = nil
	}
	return out, soak, nil
}

func gcodeQuote(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, ";\r\n\x00") {
		return "", fmt.Errorf("The printer can't start a file named %q. Rename it without semicolons, then send again.", name)
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"`, nil
}

func (h *hostSession) script(ctx context.Context, base *url.URL, script string) (int, error) {
	body, _ := json.Marshal(map[string]string{"script": script})
	return h.call(ctx, "POST", base.JoinPath("/printer/gcode/script").String(), body, nil)
}

var errStartUnknown = errors.New("start unknown")

func startBox(ctx context.Context, h *hostSession, base *url.URL, u *upload, uploaded string) error {
	quoted, err := gcodeQuote(uploaded)
	if err != nil {
		return err
	}
	if u.box.Map != nil {
		if _, err := h.script(ctx, base, "BOX_PRINT_INFO FILENAME="+quoted); err != nil {
			return fmt.Errorf("The file is on the printer but wasn't started: %w", err)
		}
		var q struct {
			Result struct {
				Status struct {
					Box struct {
						Info *struct {
							Filename string `json:"filename"`
							Tools    []struct {
								Tool *int `json:"tool"`
							} `json:"tools"`
						} `json:"print_info"`
					} `json:"box"`
				} `json:"status"`
			} `json:"result"`
		}
		if _, err := h.call(ctx, "GET", base.JoinPath("/printer/objects/query").String()+"?box=print_info", nil, &q); err != nil {
			return fmt.Errorf("The file is on the printer but wasn't started: %w", err)
		}
		info := q.Result.Status.Box.Info
		if info == nil || info.Filename != uploaded {
			return &connError{"refused", "The file is on the printer but wasn't started: the printer checked a different file. Send it again."}
		}
		used := map[int]bool{}
		for _, t := range info.Tools {
			if t.Tool == nil || used[*t.Tool] {
				return &connError{"refused", "The file is on the printer but wasn't started: the printer listed the file's filaments in a way PancakeSlicer doesn't know."}
			}
			used[*t.Tool] = true
		}
		same := len(used) == len(u.box.Map)
		for tool := range u.box.Map {
			same = same && used[tool]
		}
		if !same {
			return &connError{"refused", "The file is on the printer but wasn't started: the filaments in the file don't match the slots you chose. Choose the slots again."}
		}
	}
	code, err := h.script(ctx, base, u.box.command(quoted))
	switch {
	case err == nil:
		return nil
	case code == 0 || code >= 500:
		return errStartUnknown
	}
	return &connError{"refused", "The file is on the printer but wasn't started. " + err.Error()}
}
