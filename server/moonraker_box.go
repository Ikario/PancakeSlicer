package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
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

type boxFilament struct {
	Tool        int
	Type, Color string
}

type gcodeFile struct {
	Filaments []boxFilament
	Tools     map[int]bool
	Start     string
	Curved    bool
	Lifts     bool
	DeepTouch bool
	Contact   bool
	Head      string
	OtherHead bool
}

var gcodeFooterField = regexp.MustCompile(`^;[ \t]*(filament used \[mm\]|filament_colour|filament_type|nonplanar_clearance_mode|nonplanar_wave|nonplanar_hits|nonplanar_grazes|nonplanar_collision_tolerance|spiral_mode|vase_rim_waves|vase_rim_height|nonplanar_head|change_filament_gcode)[ \t]*=[ \t]*([^\r\n]*)`)
var changeLift = regexp.MustCompile(`z_after_toolchange\s*\+`)
var gcodeTool = regexp.MustCompile(`^T(\d{1,3})(?:[ \t;].*)?$`)
var gcodeStartValue = regexp.MustCompile(`\b(MIN_CHAMBER_TEMP|CHAMBER_TEMP)=(-?[\d.]+)`)

func readGcodeFile(path string) (*gcodeFile, error) {
	f, err := openStored(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out, fields := &gcodeFile{Tools: map[int]bool{}}, map[string]string{}
	in := bufio.NewReaderSize(f, 1<<20)
	for {
		raw, err := in.ReadSlice('\n')
		line := strings.TrimSpace(string(raw))
		for long := err; errors.Is(long, bufio.ErrBufferFull); {
			_, long = in.ReadSlice('\n')
			err = long
		}
		switch {
		case strings.HasPrefix(line, ";"):
			if m := gcodeFooterField.FindStringSubmatch(line); m != nil {
				fields[m[1]] = m[2]
			}
		case strings.HasPrefix(line, "T"):
			if m := gcodeTool.FindStringSubmatch(line); m != nil {
				tool, _ := strconv.Atoi(m[1])
				out.Tools[tool] = true
			}
		case out.Start == "" && strings.HasPrefix(line, "START_PRINT"):
			out.Start = line
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	set := func(key string) bool {
		mode := strings.TrimSpace(fields[key])
		return mode != "" && mode != "off"
	}
	_, checked := fields["nonplanar_hits"]
	waved := set("nonplanar_wave")
	rim := waveRim(func(key string) any { return fields[key] })
	out.Curved = checked || waved || rim || set("nonplanar_clearance_mode")
	out.Contact = (checked || waved) && !clearOfContact(fields)
	out.DeepTouch = out.Curved && aboveContactTolerance(fields["nonplanar_collision_tolerance"])
	out.Head = strings.Trim(strings.TrimSpace(fields["nonplanar_head"]), `"`)
	out.Lifts = changeLift.MatchString(fields["change_filament_gcode"])
	list := func(key string, i int) string {
		values := strings.Split(fields[key], ";")
		if i >= len(values) {
			return ""
		}
		return strings.Trim(strings.TrimSpace(values[i]), `"`)
	}
	for i, text := range strings.Split(fields["filament used [mm]"], ",") {
		length, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || length < 0 || math.IsNaN(length) || math.IsInf(length, 0) || i > 255 {
			out.Filaments = nil
			return out, nil
		}
		if length > 0 {
			out.Filaments = append(out.Filaments, boxFilament{Tool: i, Type: list("filament_type", i), Color: list("filament_colour", i)})
		}
	}
	return out, nil
}

// clearOfContact reports whether the engine finished its clearance check without a hit. Until it does,
// the file holds 0 hits and a placeholder far above any real number of grazes.
func clearOfContact(fields map[string]string) bool {
	hits, err := strconv.ParseUint(strings.TrimSpace(fields["nonplanar_hits"]), 10, 64)
	if err != nil || hits > 0 {
		return false
	}
	grazes, err := strconv.ParseUint(strings.TrimSpace(fields["nonplanar_grazes"]), 10, 64)
	return err == nil && grazes < 1e12
}

func (g *gcodeFile) listsEveryTool() bool {
	for tool := range g.Tools {
		if !slices.ContainsFunc(g.Filaments, func(f boxFilament) bool { return f.Tool == tool }) {
			return false
		}
	}
	return len(g.Filaments) > 0
}

func (g *gcodeFile) firmwareStart() bool { return strings.Contains(g.Start, " CHAMBER_TEMP=") }

const boxHeatedChamber = 40

func (g *gcodeFile) coldChamber() int {
	values := map[string]float64{}
	for _, m := range gcodeStartValue.FindAllStringSubmatch(g.Start, -1) {
		values[m[1]], _ = strconv.ParseFloat(m[2], 64)
	}
	if target := values["CHAMBER_TEMP"]; target > boxHeatedChamber && values["MIN_CHAMBER_TEMP"] <= 0 {
		return int(math.Round(target))
	}
	return 0
}

type boxStart struct {
	Map         map[int]int
	Trays       map[int]AMSTray
	Options     map[string]int
	Soak        *int
	ColdChamber int
	Curved      bool
}

func (b *boxStart) empty() bool {
	return b == nil || b.Trays == nil && len(b.Options) == 0 && b.Soak == nil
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

func (b *boxStart) locate(box *BoxStatus, trays []AMSTray) error {
	if box == nil || !box.Mapping || !box.Ready {
		return errors.New("the printer stopped reporting its filament slots")
	}
	b.Map = map[int]int{}
	for _, tool := range orderedKeys(b.Trays) {
		was := b.Trays[tool]
		at := slices.IndexFunc(trays, func(t AMSTray) bool { return slotID(t) == slotID(was) })
		if at < 0 || !trays[at].Present {
			return fmt.Errorf("%s was emptied during the upload", slotName(was))
		}
		now := trays[at]
		if !strings.EqualFold(now.Type, was.Type) || now.Color != was.Color || now.Name != was.Name || now.Spool != was.Spool {
			return fmt.Errorf("the filament in %s changed during the upload", slotName(was))
		}
		b.Map[tool] = now.boxSlot
	}
	return nil
}

var errStartUnknown = errors.New("start unknown")

func startBox(ctx context.Context, h *hostSession, base *url.URL, u *upload, uploaded string) error {
	quoted, err := gcodeQuote(uploaded)
	if err != nil {
		return err
	}
	if u.box.Trays != nil {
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
			return &connError{"unstarted", "The file is on the printer but wasn't started: the printer checked a different file. Send it again."}
		}
		used := map[int]bool{}
		for _, t := range info.Tools {
			if t.Tool == nil || used[*t.Tool] {
				return &connError{"unstarted", "The file is on the printer but wasn't started: the printer listed the file's filaments in a way PancakeSlicer doesn't know."}
			}
			used[*t.Tool] = true
		}
		same := len(used) == len(u.box.Trays)
		for tool := range u.box.Trays {
			same = same && used[tool]
		}
		if !same {
			return &connError{"unstarted", "The file is on the printer but wasn't started: the filaments in the file don't match the slots you chose. Choose the slots again."}
		}
		box, trays, err := fetchBox(ctx, h, base)
		if err == nil {
			err = u.box.locate(box, trays)
		}
		if err != nil {
			return &connError{"unstarted", "The file is on the printer but wasn't started: " + strings.TrimSuffix(err.Error(), ".") + ". Check the slots, then send again."}
		}
	}
	code, err := h.script(ctx, base, u.box.command(quoted))
	switch {
	case err == nil:
		return nil
	case code == 0 || code >= 500 || u.box.Soak != nil:
		return errStartUnknown
	}
	return &connError{"refused", "The file is on the printer but wasn't started. " + err.Error()}
}
