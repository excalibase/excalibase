import type { AppFormErrors, AppFormValues } from '../../../containers/appFormModel';
import { Field } from '../add/Field';
import { DISK_NOT_BACKED_UP } from '../../../../utils/diskNotice';

interface Props {
  readonly values: AppFormValues;
  readonly errors: AppFormErrors;
  readonly disabled: boolean;
  readonly onChange: (patch: Partial<AppFormValues>) => void;
}

// A persistent disk can be attached to an app that has none; an attached one is resized from its own card.
export function DiskSettings({ values, errors, disabled, onChange }: Props) {
  return (
    <div className="space-y-3 border-t border-border-primary pt-3">
      <label className="flex items-center gap-2 text-sm font-medium text-text-primary">
        <input
          type="checkbox" checked={values.diskEnabled} disabled={disabled || values.diskAttached}
          onChange={(e) => onChange(e.target.checked && Number(values.replicas) > 1 ? { diskEnabled: true, replicas: '1' } : { diskEnabled: e.target.checked })}
        />
        Persistent disk
      </label>
      <p className="text-xs text-text-tertiary">
        Files on the disk survive restarts, redeploys and pauses. An app with a disk runs one copy, and each deploy stops the old copy before the new one starts, so it is briefly unavailable. Deleting the app deletes the disk. The size is capped by the plan.
      </p>
      <p className="text-xs text-text-secondary">{DISK_NOT_BACKED_UP}</p>
      {values.diskEnabled && (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field id="app-set-mount" label="Mount path" hint="An absolute path such as /data." error={errors.diskMountPath}>
            <input id="app-set-mount" className="inp font-mono" value={values.diskMountPath} disabled={disabled || values.diskAttached} onChange={(e) => onChange({ diskMountPath: e.target.value })} />
          </Field>
          <Field id="app-set-disk-size" label={values.diskAttached ? 'Size' : 'Size (GiB)'} hint={values.diskAttached ? 'Resize it from the disk card below.' : "Whole GiB, from 1 up to the plan's cap."} error={errors.diskSize}>
            <input id="app-set-disk-size" className="inp" value={values.diskSize} disabled={disabled || values.diskAttached} onChange={(e) => onChange({ diskSize: e.target.value })} />
          </Field>
        </div>
      )}
    </div>
  );
}
