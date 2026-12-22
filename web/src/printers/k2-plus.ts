import { printerModel } from './capabilities';
import { editSetup } from './device-slots';
import { effectiveConfig, type State } from '../state/store';
import { recordOf } from '../profiles/view';
import type { PrinterRecord } from '../profiles/records';

export const K2_PLUS = 'Creality K2 Plus';
const GCODE = {
  machine_start_gcode: 'START_PRINT EXTRUDER_TEMP=[nozzle_temperature_initial_layer] BED_TEMP=[bed_temperature_initial_layer_single] MATERIAL={filament_type[initial_tool]} CHAMBER_TEMP=[overall_chamber_temperature] MIN_CHAMBER_TEMP=[chamber_minimal_temperature]\nT[initial_no_support_extruder]\n;LINE_PURGE',
  change_filament_gcode: 'G1 Z{z_after_toolchange} F600',
} as const;

const text = (value: unknown) => String([value].flat()[0] ?? '').trim();
const recordFor = (s: State, printer: string) => recordOf(s, 'machine', printer) as PrinterRecord | undefined;

export function needsFirmwareGcode(s: State, printer: string): boolean {
  const record = recordFor(s, printer);
  if (!record || printerModel(s, printer) !== K2_PLUS || !s.printerConnections.status[printer]?.box?.mapping) return false;
  const start = text(record.machine?.machine_start_gcode ?? (s.printer === printer ? effectiveConfig(s, 'machine').machine_start_gcode : undefined));
  return !/\bCHAMBER_TEMP=/.test(start) || record.swap === 'manual';
}

export const applyFirmwareGcode = (printer: string) => editSetup(printer, (record) => ({ ...record, swap: 'ams', machine: { ...record.machine, ...GCODE } }));
