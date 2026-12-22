import { useEffect, useMemo, useState } from 'react';
import { Check } from '../components/Check';
import { Dropdown } from '../components/Dropdown';
import { SlotChip } from '../components/SlotChip';
import { trayCode } from '../multinozzle/ams';
import { colourName } from '../profiles/filament-colour';
import { readBoxPlan, type BoxOption, type BoxPlan, type SendPlanSlot, type Tray } from './connections';
import { coldChamberNote } from './k2-plus';
import { slotOf } from './slots';

const MAX_SOAK = 240;
const family = (type: string) => /^[A-Z]*/.exec(type.trim().toUpperCase())![0];
const fibre = (type: string) => /[CG]F\d*$/.exec(type.replace(/[\s_-]/g, '').toUpperCase())?.[0] ?? '';
const fits = (tray: string, wanted: string) => !tray.trim() || !wanted.trim() || tray.replace(/[\s_-]/g, '').toUpperCase() === wanted.replace(/[\s_-]/g, '').toUpperCase() || !!family(tray) && family(tray) === family(wanted) && fibre(tray) === fibre(wanted);
const colourText = (colour: string | undefined) => /^#[0-9a-f]{6}/i.test(colour ?? '') ? colourName(colour!.slice(0, 7)) : '';

export interface BoxSend {
  box?: BoxPlan['box']; rows: SendPlanSlot[]; trays: Tray[]; error: string; loading: boolean;
  chosen: Record<string, string>; choose(filament: number, slot: string): void;
  values: Record<string, number>; set(id: string, value: number | null): void;
  soak?: number; setSoak(minutes: number): void;
  blocked: string; curved: boolean; coldChamber: number; ready: boolean; mismatched: string[]; body(start: boolean): Record<string, unknown>;
}

export function useBoxSend(active: boolean, job: string | null | undefined, printer: string, trayKey: string): BoxSend {
  const [plan, setPlan] = useState<BoxPlan | null>(null), [error, setError] = useState('');
  const [picks, setPicks] = useState<Record<string, string>>({}), [changed, setChanged] = useState<Record<string, number | null>>({}), [soakPick, setSoak] = useState<number>();
  useEffect(() => { setPlan(null); setPicks({}); }, [active, job, printer]);
  useEffect(() => {
    setError('');
    if (!active || !job) return;
    let live = true;
    readBoxPlan(job, printer).then((next) => { if (live) setPlan(next); }, (e: unknown) => { if (live) { setPlan(null); setError(e instanceof Error ? e.message : String(e)); } });
    return () => { live = false; };
  }, [active, job, printer, trayKey]);
  const box = plan?.box ?? undefined, trays = plan?.trays ?? [], rows = plan?.slots ?? [];
  const chosen = useMemo(() => Object.fromEntries(rows.map((row) => {
    const pick = picks[row.filament], loaded = (slot: string | undefined) => !!slot && trays.some((t) => t.present && slotOf(t) === slot);
    return [row.filament, loaded(pick) ? pick : loaded(row.tray) ? row.tray! : ''];
  })), [plan, picks]); // eslint-disable-line react-hooks/exhaustive-deps
  const values = Object.fromEntries((box?.options ?? []).flatMap((o) => {
    const value = o.id in changed ? changed[o.id] : o.optional ? null : o.default;
    return value === null ? [] : [[o.id, value]];
  }));
  const soak = box?.soak_once === undefined ? undefined : soakPick ?? box.soak_once;
  const mapped = !!box?.mapping && rows.length > 0;
  const mismatched = mapped ? rows.filter((row) => { const t = trays.find((x) => slotOf(x) === chosen[row.filament]); return !!t && !fits(t.type, row.expected.type ?? ''); }).map((row) => String(row.filament)) : [];
  return {
    box, rows, trays, error, loading: active && !!job && !plan && !error, chosen, values, soak, setSoak, mismatched,
    choose: (filament, slot) => setPicks((old) => ({ ...old, [filament]: slot })),
    set: (id, value) => setChanged((old) => ({ ...old, [id]: value })),
    blocked: plan?.blocked ?? '', curved: !!plan?.curved, coldChamber: plan?.cold_chamber ?? 0,
    ready: !active || !!plan && !plan.blocked && (!mapped || rows.every((row) => !!chosen[row.filament])),
    body: (start) => !active || !start || !box ? {} : {
      ...(mapped ? { slot_map: chosen } : {}), ...(box.options?.length ? { print_options: values } : {}), ...(soak !== undefined ? { soak_once: soak } : {}),
      ...(mismatched.length ? { override: mismatched } : {}),
    },
  };
}

function Option({ option, value, busy, set }: { option: BoxOption; value: number | undefined; busy: boolean; set(value: number | null): void }) {
  const on = value !== undefined;
  if (option.type === 'switch') return <label className="modal-check" title={option.hint}><Check checked={value === 1} disabled={busy} onCheckedChange={(next) => set(next ? 1 : 0)} />{option.label}</label>;
  return <div className="box-option" title={option.hint}>
    {option.optional ? <label className="modal-check"><Check checked={on} disabled={busy} onCheckedChange={(next) => set(next ? option.default : null)} />{option.label}</label> : <span>{option.label}</span>}
    {on && <Minutes label={option.value_label || option.label} value={value} min={option.min} max={option.max} step={option.step} busy={busy} set={set} />}
  </div>;
}

function Minutes({ label, value, min, max, step, busy, set }: { label: string; value: number; min: number; max: number; step: number; busy: boolean; set(value: number): void }) {
  const [text, setText] = useState(String(value));
  useEffect(() => setText(String(value)), [value]);
  const commit = () => {
    const typed = Number(text), next = text.trim() && Number.isFinite(typed) ? Math.min(max, Math.max(min, Math.round(typed))) : value;
    setText(String(next));
    if (next !== value) set(next);
  };
  return <span className="box-minutes"><input type="number" className="text num" aria-label={`${label}, minutes`} value={text} min={min} max={max} step={step} disabled={busy}
    onChange={(e) => { setText(e.target.value); const n = Number(e.target.value); if (e.target.value.trim() && Number.isInteger(n) && n >= min && n <= max) set(n); }} onBlur={commit} onKeyDown={(e) => { if (e.key === 'Enter') commit(); }} /> min</span>;
}

export function BoxSendSections({ send, busy, names, colours }: { send: BoxSend; busy: boolean; names: readonly string[]; colours: readonly string[] }) {
  const { box, trays, rows } = send;
  const sections = [...new Set((box?.options ?? []).map((o) => o.section ?? ''))];
  return <>
    {send.loading && <p className="send-meta" role="status">Checking your printer's slots…</p>}
    {send.blocked && <p className="warning-text" role="alert">{send.blocked}</p>}
    {send.coldChamber > 0 && <p className="send-note" role="status">{coldChamberNote(send.coldChamber)}</p>}
    {send.curved && box && <p className="warning-text">This print has curved layers. Turn off automatic spool run-out swapping on the printer first, because its lift may not clear them.</p>}
    {send.error && <p className="warning-text" role="alert">{`Couldn't read your printer's slots: ${send.error}`}</p>}
    {sections.map((section) => <div key={section} className="send-options" role="group" aria-label={section || 'Print options'}>
      {box!.options!.filter((o) => (o.section ?? '') === section).map((o) => <Option key={o.id} option={o} value={send.values[o.id]} busy={busy} set={(value) => send.set(o.id, value)} />)}
    </div>)}
    {send.soak !== undefined && <div className="send-options" role="group" aria-label="Print options"><div className="box-option"><span>Heat soak</span>
      <Minutes label="Heat soak" value={send.soak} min={0} max={MAX_SOAK} step={5} busy={busy} set={send.setSoak} /></div></div>}
    {box?.mapping && rows.length > 0 && <section className="send-section" aria-label="Filaments"><div className="send-section-head"><h3>Filaments</h3></div>
      <ul className="send-filaments">{rows.map((row) => {
        const i = row.filament - 1, picked = send.chosen[row.filament], tray = trays.find((t) => slotOf(t) === picked), wrong = send.mismatched.includes(String(row.filament));
        return <li key={row.filament}><SlotChip n={row.filament} colour={colours[i] || row.expected.color || ''} />
          <span className="send-filament-name" title={names[i]}>{names[i] || row.expected.type || `Filament ${row.filament}`}</span><span className="send-arrow" aria-hidden>→</span>
          {tray?.color && <span className="ams-swatch" style={{ background: tray.color }} aria-hidden />}
          <Dropdown className="combo box-slot" value={picked} placeholder="Pick a slot…" disabled={busy} aria-label={`Slot for filament ${row.filament}`} aria-invalid={!picked || wrong} onValueChange={(slot) => send.choose(row.filament, slot)}
            options={trays.map((t) => ({ value: slotOf(t), disabled: !t.present, label: `${trayCode(t, trays)}: ${[t.type || (t.kind === 'external' ? 'not set' : t.present ? 'unknown material' : 'empty'), colourText(t.color)].filter(Boolean).join(', ')}` }))} />
          {wrong && <span className="warning-text box-mismatch">{`Holds ${tray!.type}, but this print expects ${row.expected.type || 'another material'}.`}</span>}</li>;
      })}</ul>
      {rows.some((row) => !send.chosen[row.filament]) && <p className="warning-text">Pick a slot for every filament to print, or use Upload only.</p>}
    </section>}
  </>;
}
