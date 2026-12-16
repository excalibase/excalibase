import type { TierConfig } from '../../api/tiers';
import { DOCUMENTDB_LABEL } from '../../utils/engine';

// The engine card is a Studio choice, not a wire type: DOCUMENTDB creates a
// PostgreSQL project with documentDb set — the same request the PostgreSQL
// card's tick box sends. NONE creates the project without a database
// (EXC-426); one can be added from the project overview later.
export type Engine = 'POSTGRESQL' | 'DOCUMENTDB' | 'MYSQL' | 'NONE';

export const ENGINES: readonly { engine: Engine; icon: string; label: string; desc: string; disabled: boolean }[] = [
  { engine: 'POSTGRESQL', icon: '🐘', label: 'PostgreSQL',      desc: 'Managed Postgres',                    disabled: false },
  { engine: 'DOCUMENTDB', icon: '🍃', label: DOCUMENTDB_LABEL, desc: 'MongoDB wire protocol on PostgreSQL', disabled: false },
  { engine: 'MYSQL',      icon: '🐬', label: 'MySQL',           desc: 'MySQL 8.4, TLS required',            disabled: false },
  { engine: 'NONE',       icon: '📦', label: 'No database',     desc: 'Containers, functions and storage',  disabled: false },
];

// The server's project name rule (validateProjectIdentity): required, at most
// 100 characters once trimmed.
export const PROJECT_NAME_MAX = 100;

export interface FormFields {
  projectName: string;
  orgId: string;
  postgresVersion: string;
  needsVersion: boolean;
  engineLabel: string;
}

export type FieldErrors = Partial<Record<'projectName' | 'orgId' | 'postgresVersion', string>>;

export function validateFields({ projectName, orgId, postgresVersion, needsVersion, engineLabel }: FormFields): FieldErrors {
  const errors: FieldErrors = {};
  const name = projectName.trim();
  if (!name) errors.projectName = 'Enter a project name.';
  else if (name.length > PROJECT_NAME_MAX) errors.projectName = `Project name must be ${PROJECT_NAME_MAX} characters or fewer.`;
  if (!orgId) errors.orgId = 'Choose an organization for the project.';
  if (needsVersion && !postgresVersion) errors.postgresVersion = `Choose a ${engineLabel} version.`;
  return errors;
}

export const COPY_MEANING: Record<number, string> = {
  1: 'one copy, no standby',
  2: 'one standby with automatic failover',
  3: 'two standbys, no acknowledged write lost on failover',
};

export function tierLabel(tier: string): string {
  return tier.charAt(0) + tier.slice(1).toLowerCase();
}

// MySQL runs on at least 1Gi (the server raises a smaller plan).
const MYSQL_MIN_MEMORY = '1Gi';

function belowOneGi(memory: string): boolean {
  const mebibytes = /^(\d+)Mi$/.exec(memory);
  return mebibytes !== null && Number(mebibytes[1]) < 1024;
}

export function planMemory(tc: TierConfig, mysql: boolean): string {
  return mysql && belowOneGi(tc.memory) ? MYSQL_MIN_MEMORY : tc.memory;
}

export function tierFeatures(tc: TierConfig, mysql: boolean): string[] {
  const memory = planMemory(tc, mysql);
  return [
    tc.instances === 1 ? '1 instance' : `${tc.instances} instances`,
    `${tc.storageSize} storage`,
    `${memory} RAM`,
    `${tc.cpu} vCPU`,
    ...(tc.backupEnabled ? ['Backups'] : []),
  ];
}
