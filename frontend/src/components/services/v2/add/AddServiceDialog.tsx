import { useEffect, useState } from 'react';
import type { App } from '../../../../api/apps';
import { isValidAppName } from '../../../containers/appName';
import { toast } from '../../../../utils/toast';
import { useNavigate } from 'react-router-dom';
import type { ServiceRef } from '../panelState';
import type { ProjectServices } from '../useProjectServices';
import { AppStep } from './AppStep';
import { ChoiceStep } from './ChoiceStep';
import { DialogFrame } from './DialogFrame';
import type { AddKind } from './addModel';
import { APPS_STAGE } from '../../../../utils/stage';

interface Props {
  readonly projectId: string;
  readonly services: ProjectServices;
  readonly kind: AddKind;
  readonly step: 1 | 2;
  readonly onChange: (kind: AddKind, step: 1 | 2) => void;
  readonly onClose: () => void;
  // The service that now exists, or null when it is still being built.
  readonly onCreated: (ref: ServiceRef | null) => void;
}

// Add a service: a database or a bucket in one step, an app in two, a site or a function on its own page.
export function AddServiceDialog({ projectId, services, kind, step, onChange, onClose, onCreated }: Props) {
  const [name, setName] = useState('');
  const [locked, setLocked] = useState(false);
  const [busy, setBusy] = useState(false);
  const navigate = useNavigate();
  const onApp = step === 2 && kind === 'app';
  const nameMissing = onApp && !isValidAppName(name);
  // Once opened, step 2 stays mounted, so Back keeps what was typed there.
  const [opened, setOpened] = useState(false);
  const showApp = onApp && !nameMissing;
  if (showApp && !opened) setOpened(true);

  useEffect(() => {
    if (nameMissing) onChange('app', 1);
  }, [nameMissing, onChange]);

  const partial = (app: App, message: string) => {
    toast.error(message);
    navigate(`/project/${projectId}/containers/${app.id}/edit`);
  };

  const deployFailed = (app: App, message: string) => {
    toast.error(message);
    onCreated({ kind: 'app', id: app.id });
  };

  return (
    <DialogFrame
      titleId="add-title"
      title={onApp ? 'App from an image' : 'Add a service'}
      aside={onApp ? 'Step 2 of 2' : undefined}
      mark={onApp ? APPS_STAGE.stage : undefined}
      onBack={onApp ? () => onChange('app', 1) : undefined}
      onClose={onClose}
      locked={locked}
      busy={busy}
    >
      {opened && <div hidden={!showApp}>
        <AppStep
          projectId={projectId}
          name={name}
          databaseName={services.database?.databaseName || undefined}
          mysql={services.database?.databaseType === 'MYSQL'}
          onBack={() => onChange('app', 1)}
          onCancel={onClose}
          onCreated={(app) => onCreated({ kind: 'app', id: app.id })}
          onPartial={partial}
          onDeployFailed={deployFailed}
          onBusy={setBusy}
        />
      </div>}
      {!showApp && (
        <ChoiceStep projectId={projectId} services={services} kind={kind} name={name} onName={setName} onKind={(next) => onChange(next, 1)} onCancel={onClose} onApp={() => onChange('app', 2)} onCreated={onCreated} onSecret={setLocked} onBusy={setBusy} />
      )}
    </DialogFrame>
  );
}
