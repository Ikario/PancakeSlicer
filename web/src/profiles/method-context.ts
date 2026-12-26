import type { Config } from '../api/types';
import { toolArtifactManifest } from '../api/client';
import { effectiveConfig, resolvePreset, type State } from '../state/store';
import { K2_PLUS } from '../printers/k2-plus';
import { deriveMethodAvailability } from './capabilities';

const unmeasuredHead = (state: State, printer: Config) => String(printer.printer_model ?? '') === K2_PLUS && !!state.heads && !state.heads.some((head) => head.user && head.id === printer.nonplanar_head);

export function methodAvailability(state: State, printer = effectiveConfig(state, 'machine')) {
  const resolved = resolvePreset(state, 'machine', state.printer);
  return deriveMethodAvailability({printer:{known:!!resolved.base && !resolved.error,config:printer,unmeasured:unmeasuredHead(state, printer)},engine:{
    artifact_manifest:toolArtifactManifest}});
}
