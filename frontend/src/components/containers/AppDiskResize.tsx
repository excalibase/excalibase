import { useRef, useState } from 'react';
import { apiErrorMessage, useResizeAppDisk, type App, type AppDisk } from '../../api/apps';
import {
  MIN_DISK_MI,
  sizeToBytes,
  splitDiskSize,
  toDiskSize,
  type DiskUnit,
} from '../../utils/diskSize';
import { inputClass } from './EnvVarEditor';
import { secondaryButton } from './ContainerBits';
import { cn } from '../../utils/cn';

interface AppDiskResizeProps {
  readonly app: App & { disk: AppDisk };
}

const HINT = `Whole Mi (at least ${MIN_DISK_MI}Mi) or whole Gi, up to the plan's cap. A disk can only grow; choose a larger size.`;

export function AppDiskResize({ app }: AppDiskResizeProps) {
  const resize = useResizeAppDisk(app.projectId, app.id);
  const initial = splitDiskSize(app.disk.size);
  const [amount, setAmount] = useState(initial.amount);
  const [unit, setUnit] = useState<DiskUnit>(initial.unit);
  const current = sizeToBytes(app.disk.size);
  const target = toDiskSize(amount, unit);
  const valid = target !== null && (current === null || target.bytes > current);
  // isPending re-renders a tick late, so a second click can land before the button disables.
  const inFlight = useRef(false);
  const submit = () => {
    if (!target || inFlight.current) return;
    inFlight.current = true;
    resize.mutate(target.size, { onSettled: () => { inFlight.current = false; } });
  };

  return (
    <div className="space-y-1">
      <div className="flex items-center gap-2">
        <input
          type="number"
          min={1}
          value={amount}
          onChange={(e) => setAmount(e.target.value)}
          className={cn(inputClass, 'w-28')}
          aria-label="New disk size"
          data-testid="disk-resize-size"
        />
        <select
          value={unit}
          onChange={(e) => setUnit(e.target.value as DiskUnit)}
          className={cn(inputClass, 'w-20')}
          aria-label="Unit"
          data-testid="disk-resize-unit"
        >
          <option value="Mi">Mi</option>
          <option value="Gi">Gi</option>
        </select>
        <button
          type="button"
          disabled={!valid || resize.isPending}
          onClick={submit}
          className={secondaryButton}
          data-testid="disk-resize"
        >
          Resize disk
        </button>
      </div>
      <p className="text-xs text-text-tertiary" data-testid="disk-resize-hint">
        {HINT}
      </p>
      {resize.error && (
        <p role="alert" className="text-xs text-red-400">
          {apiErrorMessage(resize.error, 'The disk could not be resized')}
        </p>
      )}
    </div>
  );
}
