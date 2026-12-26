package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/OrcaSlicer/OrcaSlicer/server/resolve"
)

const (
	boxColourLimit   = 0.12
	boxHueLimit      = 10.
	boxNeutralChroma = 0.05
	boxFamilyPenalty = 0.05
)

func oklab(colour string) ([3]float64, bool) {
	hex := strings.TrimPrefix(strings.TrimSpace(colour), "#")
	if len(hex) != 6 && len(hex) != 8 {
		return [3]float64{}, false
	}
	var rgb [3]float64
	for i := range rgb {
		n, err := strconv.ParseUint(hex[2*i:2*i+2], 16, 8)
		if err != nil {
			return [3]float64{}, false
		}
		v := float64(n) / 255
		if v <= 0.04045 {
			rgb[i] = v / 12.92
		} else {
			rgb[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	l := math.Cbrt(0.4122214708*rgb[0] + 0.5363325363*rgb[1] + 0.0514459929*rgb[2])
	m := math.Cbrt(0.2119034982*rgb[0] + 0.6806995451*rgb[1] + 0.1073969566*rgb[2])
	s := math.Cbrt(0.0883024619*rgb[0] + 0.2817188376*rgb[1] + 0.6299787005*rgb[2])
	return [3]float64{0.2104542553*l + 0.7936177850*m - 0.0040720468*s,
		1.9779984951*l - 2.4285922050*m + 0.4505937099*s,
		0.0259040371*l + 0.7827717662*m - 0.8086757660*s}, true
}

func colourDistance(a, b string) (float64, bool) {
	x, okX := oklab(a)
	y, okY := oklab(b)
	if !okX || !okY {
		return 0, false
	}
	if math.Hypot(x[1], x[2]) >= boxNeutralChroma && math.Hypot(y[1], y[2]) >= boxNeutralChroma {
		hue := math.Abs(math.Atan2(x[2], x[1])-math.Atan2(y[2], y[1])) * 180 / math.Pi
		if math.Min(hue, 360-hue) > boxHueLimit {
			return 0, false
		}
	}
	return math.Sqrt(math.Pow((x[0]-y[0])/2, 2) + math.Pow(x[1]-y[1], 2) + math.Pow(x[2]-y[2], 2)), true
}

var fibreFill = regexp.MustCompile(`[CG]F\d*$`)

func materialCost(a, b string) (float64, bool) {
	a, b = strings.ToUpper(strings.TrimSpace(a)), strings.ToUpper(strings.TrimSpace(b))
	if a == "" || b == "" {
		return boxFamilyPenalty, true
	}
	exact := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || r == '-' || r == '_' {
				return -1
			}
			return r
		}, s)
	}
	if exact(a) == exact(b) {
		return 0, true
	}
	family := func(s string) string {
		if at := strings.IndexFunc(s, func(r rune) bool { return r < 'A' || r > 'Z' }); at >= 0 {
			return s[:at]
		}
		return s
	}
	if f := family(a); f != "" && f == family(b) && fibreFill.FindString(exact(a)) == fibreFill.FindString(exact(b)) {
		return boxFamilyPenalty, true
	}
	return 0, false
}

func suggestBoxTrays(used []boxFilament, trays []AMSTray) map[int]*AMSTray {
	type candidate struct {
		tool int
		tray *AMSTray
		cost float64
	}
	var all []candidate
	for _, f := range used {
		for i := range trays {
			t := &trays[i]
			if !t.Present {
				continue
			}
			colour, ok := colourDistance(f.Color, t.Color)
			material, fits := materialCost(f.Type, t.Type)
			if ok && fits && colour <= boxColourLimit {
				all = append(all, candidate{f.Tool, t, colour + material})
			}
		}
	}
	rank := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(all, func(a, b candidate) int {
		switch {
		case a.cost != b.cost:
			if a.cost < b.cost {
				return -1
			}
			return 1
		case rank(a.tray.boxSlot != a.tool) != rank(b.tray.boxSlot != b.tool):
			return rank(a.tray.boxSlot != a.tool) - rank(b.tray.boxSlot != b.tool)
		case rank(a.tray.Kind == "external") != rank(b.tray.Kind == "external"):
			return rank(a.tray.Kind == "external") - rank(b.tray.Kind == "external")
		}
		return a.tray.boxSlot - b.tray.boxSlot
	})
	out, taken := map[int]*AMSTray{}, map[int]bool{}
	for _, shared := range []bool{false, true} {
		for _, c := range all {
			if out[c.tool] == nil && (shared || !taken[c.tray.boxSlot]) {
				out[c.tool], taken[c.tray.boxSlot] = c.tray, true
			}
		}
	}
	return out
}

func boxPlanOf(lib *resolve.Library, req *resolve.Request, used []boxFilament, trays []AMSTray) sendPlan {
	assigned := map[int]string{}
	slots, uncoloured := map[int]string{}, map[int]bool{}
	if req != nil && lib != nil {
		if printer := lib.Printers[req.Printer]; printer != nil {
			for i, id := range req.Slots {
				slots[i] = id
				at := printer.SlotIndex(id)
				if at >= 0 {
					uncoloured[i] = printer.Slots[at].Colour == ""
					if ref, ok := resolve.ParseTray(printer.Slots[at].Tray); ok {
						assigned[i] = ref.String()
					}
				}
			}
		}
	}
	byID := func(id string) *AMSTray {
		for i := range trays {
			if id != "" && slotID(trays[i]) == id {
				return &trays[i]
			}
		}
		return nil
	}
	matchable := slices.DeleteFunc(slices.Clone(used), func(f boxFilament) bool { return uncoloured[f.Tool] })
	suggested := suggestBoxTrays(matchable, trays)
	plan := sendPlan{Slots: []sendSlot{}}
	for _, f := range used {
		row := sendSlot{Filament: f.Tool + 1, Slot: slots[f.Tool], Used: true, State: "unassigned", Expected: sendMaterial{f.Type, f.Color}}
		if t := byID(assigned[f.Tool]); t != nil && t.Present && (t.Type != "" || t.Kind == "external") {
			row.tray, row.State = t, "confirmed"
			if _, fits := materialCost(t.Type, f.Type); !fits {
				row.State = "mismatch"
			}
		}
		if t := suggested[f.Tool]; row.tray == nil && t != nil {
			row.tray, row.State = t, "suggested"
		}
		if row.tray != nil {
			row.Tray, row.Reported = slotID(*row.tray), &sendMaterial{row.tray.Type, row.tray.Color}
		}
		plan.Slots = append(plan.Slots, row)
	}
	return plan
}

func boxMapOf(plan sendPlan, trays []AMSTray, chosen map[string]string, override []string, printer string) (map[int]AMSTray, *failure) {
	refuse := func(code string, args ...any) *failure { f := newFailure(code, args...); return &f }
	out := map[int]AMSTray{}
	if chosen == nil {
		for _, row := range plan.Slots {
			if row.State != "confirmed" {
				return nil, refuse("box_slot_choice_needed", row.Filament, printer)
			}
			out[row.Filament-1] = *row.tray
		}
		return out, nil
	}
	if len(chosen) != len(plan.Slots) {
		return nil, refuse("box_slot_choice_incomplete", printer)
	}
	for _, row := range plan.Slots {
		number := fmt.Sprint(row.Filament)
		id, ok := chosen[number]
		if !ok {
			return nil, refuse("box_slot_choice_incomplete", printer)
		}
		at := slices.IndexFunc(trays, func(t AMSTray) bool { return slotID(t) == id })
		if at < 0 {
			return nil, refuse("slot_tray_missing", row.Filament, id, printer)
		}
		t := trays[at]
		if !t.Present {
			return nil, refuse("slot_tray_empty", row.Filament, slotName(t), printer, row.Expected.Type)
		}
		if _, fits := materialCost(t.Type, row.Expected.Type); !fits && !containsString(override, number) {
			return nil, refuse("slot_mismatch", row.Filament, slotName(t), t.Type, printer, row.Expected.Type)
		}
		out[row.Filament-1] = t
	}
	return out, nil
}

func slotName(t AMSTray) string {
	if t.Kind == "external" {
		return "External spool"
	}
	return fmt.Sprintf("CFS %d slot %d", t.AMS+1, t.Slot+1)
}

type boxRefusal struct {
	failure
	Plan *sendPlan `json:"plan,omitempty"`
}

func (s *Server) boxPlan(j *Job, p *PrinterConfig, trays []AMSTray) (sendPlan, *gcodeFile, error) {
	file, err := readGcodeFile(j.OutputPath(j.Request.Output))
	if err != nil {
		return sendPlan{}, nil, err
	}
	lib, err := s.libraryDocument()
	if err != nil {
		return sendPlan{}, nil, err
	}
	if lib == nil {
		return boxPlanOf(nil, j.Request.Library, file.Filaments, trays), file, nil
	}
	if printer := lib.Printers[p.Printer]; file.Curved && printer != nil && printer.Model == resolve.K2Plus {
		file.OtherHead = !currentHead(s.catalog, printer, file.Head)
		// Only some curved methods write their contact count in the file, so every curved file is checked again.
		if !file.OtherHead && !file.Contact {
			v := j.morphClearance(s.cfg)
			file.Contact = !v.Checked || v.Hits > 0
		}
	}
	return boxPlanOf(lib, j.Request.Library, file.Filaments, trays), file, nil
}

// currentHead reports whether a file was sliced for the measured head that the printer uses now.
func currentHead(catalog *resolve.Catalog, printer *resolve.Printer, head string) bool {
	return resolve.FirstConfigText(printer.Machine["nonplanar_head"]) == head && !catalog.UnmeasuredHead(printer.Model, head)
}

func (s *Server) getBoxPlan(w http.ResponseWriter, r *http.Request, j *Job, p *PrinterConfig) {
	if j.AwaitFinished(r.Context()) != StateDone || j.Request.Output != "gcode" {
		fail(w, 409, "wait_slicing_finish_before")
		return
	}
	box, trays, err := s.boxAtPrinter(r.Context(), p)
	if err != nil {
		fail(w, 409, "box_status_failed", err.Error())
		return
	}
	plan, file := sendPlan{Slots: []sendSlot{}}, &gcodeFile{}
	if box != nil && box.Mapping {
		if !box.Ready {
			fail(w, 409, "box_slots_unready", p.Name)
			return
		}
		if plan, file, err = s.boxPlan(j, p, trays); err != nil {
			fail(w, 500, "couldnt_read_exported_print")
			return
		}
	}
	out := map[string]any{"slots": plan.Slots, "box": box, "trays": trays, "curved": file.Curved, "cold_chamber": file.coldChamber()}
	if refused := s.boxStartRefusal(p, box, file); refused != nil {
		out["blocked"] = refused.Error + " " + refused.Step
	}
	writeJSON(w, 200, out)
}

func (s *Server) isK2Plus(p *PrinterConfig) bool {
	lib, err := s.libraryDocument()
	return err == nil && lib != nil && lib.Printers[p.Printer] != nil && lib.Printers[p.Printer].Model == resolve.K2Plus
}

func (s *Server) boxStartRefusal(p *PrinterConfig, box *BoxStatus, file *gcodeFile) *failure {
	return boxFileRefusal(p.Name, s.isK2Plus(p), box, file)
}

func boxFileRefusal(name string, k2Plus bool, box *BoxStatus, file *gcodeFile) *failure {
	refuse := func(code string) *failure { f := newFailure(code, name); return &f }
	switch {
	case k2Plus && file != nil && file.DeepTouch:
		return refuse("box_curved_contact")
	case k2Plus && file != nil && file.OtherHead:
		return refuse("box_curved_head")
	case k2Plus && file != nil && file.Contact:
		return refuse("box_curved_hits")
	case box == nil || !box.Mapping:
		if k2Plus {
			return refuse("box_missing")
		}
	case !file.listsEveryTool():
		return refuse("box_filaments_unknown")
	case !file.firmwareStart():
		return refuse("box_start_gcode")
	case file.Curved && len(file.Tools) > 1 && !file.Lifts:
		return refuse("box_curved_lift")
	}
	return nil
}

func (s *Server) boxStartOf(ctx context.Context, j *Job, p *PrinterConfig, chosen map[string]string, options map[string]int, soak *int, override []string) (*boxStart, *boxRefusal) {
	refuse := func(code string, args ...any) *boxRefusal { return &boxRefusal{failure: newFailure(code, args...)} }
	box, trays, err := s.boxAtPrinter(ctx, p)
	if err != nil {
		return nil, refuse("box_status_failed", err.Error())
	}
	out := &boxStart{}
	if out.Options, out.Soak, err = checkPrintOptions(box, options, soak); err != nil {
		return nil, refuse("print_options_invalid", err.Error())
	}
	if box == nil || !box.Mapping {
		if failed := s.boxStartRefusal(p, box, nil); failed != nil {
			return nil, &boxRefusal{failure: *failed}
		}
		if chosen != nil {
			return nil, refuse("box_missing", p.Name)
		}
		return out, nil
	}
	if !box.Ready {
		return nil, refuse("box_slots_unready", p.Name)
	}
	plan, file, err := s.boxPlan(j, p, trays)
	if err != nil {
		return nil, refuse("couldnt_read_exported_print")
	}
	if failed := s.boxStartRefusal(p, box, file); failed != nil {
		return nil, &boxRefusal{failure: *failed, Plan: &plan}
	}
	mapped, failed := boxMapOf(plan, trays, chosen, override, p.Name)
	if failed != nil {
		if hint := plan.suggestion(); chosen == nil && hint != "" {
			failed.Error += " Slots that match: " + hint + "."
		}
		return nil, &boxRefusal{failure: *failed, Plan: &plan}
	}
	out.Trays, out.ColdChamber, out.Curved = mapped, file.coldChamber(), file.Curved
	return out, nil
}

func (p sendPlan) suggestion() string {
	var pairs []string
	for _, row := range p.Slots {
		if row.Tray == "" || row.State == "mismatch" {
			return ""
		}
		pairs = append(pairs, fmt.Sprintf("%d=%s", row.Filament, row.Tray))
	}
	return strings.Join(pairs, ",")
}

type sendChoices struct {
	SlotMap  map[string]string `json:"slot_map,omitempty"`
	Options  map[string]int    `json:"print_options,omitempty"`
	Soak     *int              `json:"soak_once,omitempty"`
	Override []string          `json:"override,omitempty"`
}

func (c sendChoices) fields() map[string]any {
	raw, _ := json.Marshal(c)
	out := map[string]any{}
	json.Unmarshal(raw, &out)
	return out
}

func (c sendChoices) query(q url.Values) {
	for key, value := range c.fields() {
		raw, _ := json.Marshal(value)
		q.Set(key, string(raw))
	}
}

func parseSendChoices(slots, options, soak, override string) (sendChoices, error) {
	var out sendChoices
	pairs := func(flag, text string, each func(key, value string) error) error {
		for _, entry := range strings.Split(text, ",") {
			key, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
			if !ok || key == "" || value == "" {
				return usage("%s needs name=value pairs separated by commas", flag)
			}
			if err := each(key, value); err != nil {
				return err
			}
		}
		return nil
	}
	if slots != "" {
		out.SlotMap = map[string]string{}
		if err := pairs("--slots", slots, func(k, v string) error {
			if _, repeated := out.SlotMap[k]; repeated {
				return usage("--slots names filament %s twice", k)
			}
			out.SlotMap[k] = v
			return nil
		}); err != nil {
			return out, err
		}
	}
	if options != "" {
		out.Options = map[string]int{}
		if err := pairs("--print-options", options, func(k, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil {
				return usage("--print-options needs whole numbers")
			}
			out.Options[k] = n
			return nil
		}); err != nil {
			return out, err
		}
	}
	if soak != "" {
		n, err := strconv.Atoi(soak)
		if err != nil {
			return out, usage("--soak-once needs whole minutes")
		}
		out.Soak = &n
	}
	if override != "" {
		out.Override = strings.Split(override, ",")
	}
	return out, nil
}
