import { useAppTemplates, type TemplateFit } from '../../../../api/appTemplates';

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

// The plan fit of this project, read from its app templates; undefined until they load.
export const usePlanFit = (projectId: string): TemplateFit | undefined => useAppTemplates(projectId).data?.[0]?.fit;
