import type { DatabaseInstance } from '../../../../types';
import { Fact } from '../../../services/v2/sections';
import { engineLabel, isMySQLProject } from '../../../../utils/engine';
import { describeBackupSchedule } from '../../../../utils/backupSchedule';
import { formatInstant } from '../../../../utils/instant';
import { PageSection } from '../ProjectPage';
import { countOf } from '../../../../utils/plural';
import { BetaMark } from '../../../ui/v2/BetaMark';
import { MYSQL_STAGE } from '../../../../utils/stage';

const DASH = '-';

export function ProjectFactsCard({ project }: { readonly project: DatabaseInstance }) {
  const mysql = isMySQLProject(project);
  const engine = engineLabel(project);
  const facts: [string, React.ReactNode][] = [
    ['Display Name', project.projectName || DASH],
    ['Database Type', mysql ? <>{engine} <BetaMark stage={MYSQL_STAGE.stage} /></> : engine],
    ['Tier', project.tier],
    [mysql ? 'MySQL Version' : 'PostgreSQL Version', (mysql ? project.mysqlVersion : project.postgresVersion) || DASH],
    ['Database Name', project.databaseName || DASH],
    ['Created', project.createdAt ? formatInstant(project.createdAt) : DASH],
    ['Updated', project.updatedAt ? formatInstant(project.updatedAt) : DASH],
  ];
  return (
    <PageSection id="settings-facts" title="Project">
      <dl className="grid grid-cols-1 gap-3 sm:grid-cols-2">{facts.map(([label, value]) => <Fact key={label} label={label}>{value}</Fact>)}</dl>
    </PageSection>
  );
}

export function BackupConfigCard({ project }: { readonly project: DatabaseInstance }) {
  return (
    <PageSection id="settings-backup" title="Backup configuration" testId="backup-config-card">
      <dl className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <Fact label="Enabled">{project.backupEnabled ? 'Yes' : 'No'}</Fact>
        <Fact label="Schedule">{project.backupSchedule ? describeBackupSchedule(project.backupSchedule) : DASH}</Fact>
        <Fact label="Retention">{project.backupRetentionDays ? countOf(project.backupRetentionDays, 'day') : DASH}</Fact>
      </dl>
    </PageSection>
  );
}
