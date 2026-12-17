import { useAppTemplates, type TemplateFit } from '../../../../api/appTemplates';

// What one app gets on the project's plan. The figures come from the same platform sizing the pod runs with
// (app-templates fit), so the form never shows a database size or a copy of its own.
export function appSizeNote(fit: TemplateFit | undefined): string | undefined {
  if (!fit) return undefined;
  const plan = fit.plan.charAt(0) + fit.plan.slice(1).toLowerCase();
  return `${plan} plan: each app gets ${fit.appCpu} CPU · ${fit.appMemory} memory.`;
}

// The plan fit of this project, read from its app templates; undefined until they load.
export const usePlanFit = (projectId: string): TemplateFit | undefined => useAppTemplates(projectId).data?.[0]?.fit;
