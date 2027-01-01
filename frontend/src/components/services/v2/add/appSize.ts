import { useAppTemplates, type TemplateFit } from '../../../../api/appTemplates';
import type { TierConfig } from '../../../../api/tiers';
import type { TierType } from '../../../../types';

// What one app gets on the project's plan. The figures come from the same platform sizing the pod runs with
// (app-templates fit), so the form never shows a database size or a copy of its own.
export function appSizeNote(fit: TemplateFit | undefined): string | undefined {
  if (!fit) return undefined;
  const plan = fit.plan.charAt(0) + fit.plan.slice(1).toLowerCase();
  return `${plan} plan: each app gets ${formatAppSize(fit.appCpu, fit.appMemory)}.`;
}

const CPU_QUANTITY = /^(\d+(?:\.\d+)?)(m?)$/;
const MEMORY_QUANTITY = /^(\d+(?:\.\d+)?)(Mi|Gi)$/;

// Kubernetes writes a size as 250m and 256Mi; people read 0.25 vCPU and 256 MiB. A quantity this cannot read is
// shown as the platform wrote it, never as a guessed number.
export function formatAppSize(cpu: string, memory: string): string {
  return `${vcpuOf(cpu)} · ${memoryOf(memory)}`;
}

function vcpuOf(quantity: string): string {
  const match = CPU_QUANTITY.exec(quantity);
  if (!match) return `${quantity} CPU`;
  const cores = match[2] === 'm' ? Number(match[1]) / 1000 : Number(match[1]);
  return `${Number(cores.toFixed(3))} vCPU`;
}

function memoryOf(quantity: string): string {
  const match = MEMORY_QUANTITY.exec(quantity);
  return match ? `${match[1]} ${match[2]}B` : `${quantity} memory`;
}

// How many of the plan's apps this project has, said before the form; `full` when the server would refuse one more
// (EXC-524). Previews are not in the list and do not count. Nothing until the plan is known: the server decides then.
export function appRoom(fit: TemplateFit | undefined, held: number): { readonly note: string; readonly full: boolean } | undefined {
  if (fit?.appsAllowed === undefined) return undefined;
  const plan = fit.plan.charAt(0) + fit.plan.slice(1).toLowerCase();
  const full = held >= fit.appsAllowed;
  const used = `${plan} plan: this project uses ${held} of its ${fit.appsAllowed} apps.`;
  return { full, note: full && held > 0 ? `${used} Delete one to add another.` : used };
}

// The plan fit of this project, read from its app templates; undefined until they load.
export const usePlanFit = (projectId: string): TemplateFit | undefined => useAppTemplates(projectId).data?.[0]?.fit;

const NEUTRAL_DATABASE_NOTE = "A database's size follows your organization's plan.";
const IDLE_LINE = 'Pauses when idle; you pay disk only while paused.';

// What one database gets on the org's plan, from that plan's own tier row. Until the plan or its row is known
// (or on an install with no plan rows) the line names no size: never the Free figures by default. The idle line
// is only for a Free database on an install whose server says serverless is on.
export function databaseSizeNote(plan: TierType | undefined, tiers: TierConfig[] | undefined, serverlessOn: boolean): string {
  const row = plan ? tiers?.find((tier) => tier.tier === plan) : undefined;
  if (!plan || !row) return NEUTRAL_DATABASE_NOTE;
  const copies = row.instances > 1 ? `, ${row.instances} copies` : '';
  const sizes = `Each database on the ${plan.charAt(0) + plan.slice(1).toLowerCase()} plan: ${formatAppSize(row.cpu, row.memory)} · ${diskOf(row.storageSize)} disk${copies}.`;
  return plan === 'FREE' && serverlessOn ? `${sizes} ${IDLE_LINE}` : sizes;
}

function diskOf(quantity: string): string {
  const match = MEMORY_QUANTITY.exec(quantity);
  return match ? `${match[1]} ${match[2]}B` : quantity;
}
