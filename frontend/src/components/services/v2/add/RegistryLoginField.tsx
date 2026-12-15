import { Field } from './Field';
import { PUBLIC_IMAGE } from './registryHost';

export const ADD_LOGIN = 'add';

export interface NewLogin {
  readonly registry: string;
  readonly username: string;
  readonly password: string;
}

interface Props {
  readonly saved: readonly string[];
  readonly choice: string;
  readonly login: NewLogin;
  readonly error?: string;
  readonly onChoice: (choice: string) => void;
  readonly onLogin: (login: NewLogin) => void;
}

// A login is the project's credential for one registry; a deploy uses the one that matches its image.
export function RegistryLoginField({ saved, choice, login, error, onChoice, onLogin }: Props) {
  const set = (patch: Partial<NewLogin>) => onLogin({ ...login, ...patch });
  return (
    <div className="flex flex-col gap-2">
      <Field id="app-registry-login" label="Registry login" error={error}>
        <select id="app-registry-login" className="inp" value={choice} onChange={(event) => onChoice(event.target.value)}>
          <option value={PUBLIC_IMAGE}>Public image</option>
          {saved.map((registry) => <option key={registry} value={registry}>{registry} · saved login</option>)}
          <option value={ADD_LOGIN}>+ Add a login</option>
        </select>
      </Field>
      {choice === ADD_LOGIN && (
        <div className="grid gap-2 sm:grid-cols-3">
          <Field id="app-login-registry" label="Registry"><input id="app-login-registry" className="inp" value={login.registry} placeholder="ghcr.io" onChange={(event) => set({ registry: event.target.value })} /></Field>
          <Field id="app-login-user" label="Username"><input id="app-login-user" className="inp" value={login.username} autoComplete="off" onChange={(event) => set({ username: event.target.value })} /></Field>
          <Field id="app-login-secret" label="Password or token"><input id="app-login-secret" className="inp" type="password" value={login.password} autoComplete="new-password" onChange={(event) => set({ password: event.target.value })} /></Field>
        </div>
      )}
    </div>
  );
}
