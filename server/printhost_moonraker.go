package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type moonrakerDriver struct{ baseDriver }

func (moonrakerDriver) capabilities() printerCapabilities {
	return printerCapabilities{label: "Klipper (Moonraker)", hostType: "moonraker", output: "gcode", skipObjects: true}
}

func (moonrakerDriver) probe(ctx context.Context, p *PrinterConfig, u *url.URL) *url.URL {
	if u.Scheme != "http" || u.Port() != "" || moonrakerAnswers(ctx, p, u) {
		return nil
	}
	alt := &url.URL{Scheme: "http", Host: net.JoinHostPort(u.Hostname(), "7125")}
	if !moonrakerAnswers(ctx, p, alt) {
		return nil
	}
	return alt
}

func (moonrakerDriver) test(ctx context.Context, p *PrinterConfig, secret string) PrinterTest {
	h, base, result := testHTTP(ctx, p, secret, "/server/info")
	if !result.OK {
		return result
	}
	var info struct {
		Result struct {
			Klippy string `json:"klippy_state"`
		} `json:"result"`
	}
	if _, err := h.call(ctx, "GET", base.JoinPath("/server/info").String(), nil, &info); err == nil && info.Result.Klippy != "" && info.Result.Klippy != "ready" {
		result.Message += "; Klipper is " + info.Result.Klippy
	}
	return result
}

func (moonrakerDriver) send(ctx context.Context, u *upload) (string, error) {
	h, base, err := httpSession(ctx, u.printer, u.secret)
	if err != nil {
		return "", err
	}
	if err := h.preflight(ctx, base.JoinPath("/server/info").String()); err != nil {
		return "", err
	}
	autostart := u.start
	if u.start {
		box, _, err := fetchBox(ctx, h, base)
		if err != nil {
			return "", err
		}
		if box != nil && box.Mapping && (u.box == nil || u.box.Trays == nil) {
			return "", &connError{"unstarted", "This printer needs a slot for every filament before it can start. Open Send to printer and pick the slots."}
		}
		if u.box != nil && u.box.Trays != nil && (box == nil || !box.Mapping) {
			return "", &connError{"unstarted", "The printer no longer accepts slot choices, so nothing was sent. Check its firmware, then send again."}
		}
		autostart = u.box.empty()
	}
	resp, err := h.upload(u, func(body io.Reader) (*http.Request, error) {
		return multipartUpload(ctx, base.JoinPath("server/files/upload").String(), "file", u.filename, u.size, body, [][2]string{{"root", "gcodes"}, {"print", fmt.Sprint(autostart)}})
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if u.start && !autostart {
		return startUploaded(ctx, h, base, u, resp.Body)
	}
	if u.start {
		var reply struct {
			Started bool `json:"print_started"`
			Queued  bool `json:"print_queued"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err := decodeLoose(raw, &reply); err != nil || !reply.Started {
			u.outcome = "unconfirmed"
			if reply.Queued {
				return u.placed() + " and queued the print.", nil
			}
			return u.placed() + ", though " + u.printer.Name + " hasn't said it started printing yet—check its screen before sending again.", nil
		}
	}
	return u.done(), nil
}

func startUploaded(ctx context.Context, h *hostSession, base *url.URL, u *upload, saved io.Reader) (string, error) {
	var reply struct {
		Item struct {
			Path string `json:"path"`
			Root string `json:"root"`
		} `json:"item"`
	}
	if err := json.NewDecoder(io.LimitReader(saved, 64<<10)).Decode(&reply); err != nil || reply.Item.Path == "" || reply.Item.Root != "gcodes" {
		return "", &connError{"unstarted", "The upload finished, but the printer didn't confirm where it saved the file, so the print wasn't started."}
	}
	u.starting()
	switch err := startBox(ctx, h, base, u, reply.Item.Path); {
	case errors.Is(err, errStartUnknown):
		u.outcome = "unconfirmed"
		return u.placed() + ", but the connection dropped while starting. It isn't known whether the print started. Check " + u.printer.Name + " before sending again.", nil
	case err != nil:
		return "", err
	}
	message := u.done()
	if u.box.ColdChamber > 0 {
		message += fmt.Sprintf(" It won't wait for the chamber to reach %d °C. Set Minimal chamber temperature in the filament settings to make it wait.", u.box.ColdChamber)
	}
	if u.box.Curved {
		message += " It has curved layers, so automatic spool run-out swapping must be off on the printer: its lift may not clear them."
	}
	return message, nil
}

func (moonrakerDriver) status(ctx context.Context, mon *monitor, secret string) error {
	return pollHTTP(ctx, mon, secret, statusMoonraker)
}

func (moonrakerDriver) control(ctx context.Context, _ *Server, p *PrinterConfig, secret, action string) (*commandResult, error) {
	h, base, err := httpSession(ctx, p, secret)
	if err != nil {
		return nil, err
	}
	verb := map[string]string{"stop": "cancel", "pause": "pause", "resume": "resume"}[action]
	_, err = h.call(ctx, "POST", base.JoinPath("/printer/print", verb).String(), []byte("{}"), nil)
	return nil, err
}

func (moonrakerDriver) controlDevice(ctx context.Context, _ *Server, p *PrinterConfig, secret string, in bambuControlRequest, st PrinterStatus) (*commandResult, error) {
	var script string
	var err error
	if in.Control == "chamber" || in.Control == "fan" {
		script, err = moonrakerControlScript(st, in)
	} else {
		script, err = heaterGcode(in)
	}
	if err != nil {
		return nil, err
	}
	h, base, err := httpSession(ctx, p, secret)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"script": script})
	_, err = h.call(ctx, "POST", base.JoinPath("printer/gcode/script").String(), body, nil)
	return nil, err
}

func (moonrakerDriver) skip(ctx context.Context, s *Server, p *PrinterConfig, secret string, ids []string) (*commandResult, error) {
	script, err := moonrakerSkipScript(ids)
	if err != nil {
		return nil, err
	}
	failed := func(state CommandState, code string, args ...any) (*commandResult, error) {
		f := newFailure(code, args...)
		return &commandResult{State: state, Error: f.Error, Code: f.Code, Step: f.Step}, nil
	}
	h, base, err := httpSession(ctx, p, secret)
	if err != nil {
		return failed("", "control_not_sent", redact(err.Error(), secret))
	}
	body, _ := json.Marshal(map[string]string{"script": script})
	_, err = h.call(ctx, "POST", base.JoinPath("printer/gcode/script").String(), body, nil)
	if err != nil && ctx.Err() == nil {
		return failed("", "control_not_sent", redact(err.Error(), secret))
	}
	s.sends.hub.poke(p.Printer)
	if st, ok := s.sends.hub.watched(ctx, p.Printer, controlWait, func(st PrinterStatus) bool { return st.skipped(ids) }); !ok || !st.skipped(ids) {
		return failed(CommandUnconfirmed, "control_unconfirmed", p.Name, "the skip")
	}
	return &commandResult{State: CommandConfirmed}, nil
}

func (moonrakerDriver) cameras(ctx context.Context, p *PrinterConfig) (cameraList, error) {
	secret, err := p.secret()
	if err != nil {
		return nil, err
	}
	h, base, err := httpSession(ctx, p, secret)
	if err != nil {
		return nil, err
	}
	var response struct {
		Result struct {
			Webcams []struct {
				Name     string `json:"name"`
				Enabled  bool   `json:"enabled"`
				Stream   string `json:"stream_url"`
				Snapshot string `json:"snapshot_url"`
				Service  string `json:"service"`
			} `json:"webcams"`
		} `json:"result"`
	}
	if _, err = h.call(ctx, "GET", base.JoinPath("server/webcams/list").String(), nil, &response); err != nil {
		return nil, err
	}
	list := cameraList{}
	for _, cam := range response.Result.Webcams {
		if cam.Enabled {
			stream := cam.Stream
			if strings.Contains(strings.ToLower(cam.Service), "webrtc") || strings.Contains(stream, "webrtc") {
				stream = cam.Snapshot
			}
			list.addHTTP(ctx, p, base, cam.Name, stream)
		}
	}
	return list, nil
}

func moonrakerAnswers(ctx context.Context, p *PrinterConfig, base *url.URL) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	client, err := hostClient(ctx, p, base)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base.JoinPath("server/info").String(), nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return true
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false
	}
	var info struct {
		Result *struct {
			Klippy *string `json:"klippy_state"`
		} `json:"result"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return decodeLoose(raw, &info) == nil && info.Result != nil && info.Result.Klippy != nil
}
