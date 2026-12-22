import { printerModel } from './capabilities';
import { editSetup } from './device-slots';
import { effectiveConfig, type State } from '../state/store';
import { recordOf } from '../profiles/view';
import type { Config } from '../api/types';
import type { PrinterRecord } from '../profiles/records';

export const K2_PLUS = 'Creality K2 Plus';
const GCODE = {
  machine_start_gcode: 'START_PRINT EXTRUDER_TEMP=[nozzle_temperature_initial_layer] BED_TEMP=[bed_temperature_initial_layer_single] MATERIAL={filament_type[initial_tool]} CHAMBER_TEMP=[overall_chamber_temperature] MIN_CHAMBER_TEMP=[chamber_minimal_temperature]\nT[initial_no_support_extruder]\n;LINE_PURGE',
  change_filament_gcode: 'G1 Z{z_after_toolchange + 0.4} F600',
} as const;

const text = (value: unknown) => String([value].flat()[0] ?? '').trim();
const recordFor = (s: State, printer: string) => recordOf(s, 'machine', printer) as PrinterRecord | undefined;

export function needsFirmwareGcode(s: State, printer: string): boolean {
  const record = recordFor(s, printer);
  if (!record || printerModel(s, printer) !== K2_PLUS || !s.printerConnections.status[printer]?.box?.mapping) return false;
  const own = s.printer === printer ? effectiveConfig(s, 'machine') : {}, code = (key: keyof typeof GCODE) => text(record.machine?.[key] ?? own[key]);
  return !/\bCHAMBER_TEMP=/.test(code('machine_start_gcode')) || !/z_after_toolchange\s*\+/.test(code('change_filament_gcode')) || /\bY245\b/.test(code('change_filament_gcode')) || record.swap === 'manual';
}

export const applyFirmwareGcode = (printer: string) => editSetup(printer, (record) => ({ ...record, swap: 'ams', machine: { ...record.machine, ...GCODE } }));

export const coldChamberNote = (target: number) => `This print won't wait for the chamber to reach ${target} °C. Set Minimal chamber temperature in the filament settings to make it wait.`;

export function coldChamber(machine: Config, filament: Config): number {
  const target = Number(text(filament.chamber_temperature)), minimum = Number(text(filament.chamber_minimal_temperature));
  return text(machine.printer_model) === K2_PLUS && /\bCHAMBER_TEMP=/.test(text(machine.machine_start_gcode)) && target > 40 && !(minimum > 0) ? target : 0;
}
