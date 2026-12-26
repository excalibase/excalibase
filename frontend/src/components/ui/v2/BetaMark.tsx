import type { Stage } from '../../../utils/stage';

const WORDS: Readonly<Record<Stage, string>> = { alpha: 'Alpha', beta: 'Beta' };

// The small mark beside the name of something that is still being improved: "Beta", or "Alpha" for an early stage.
export function BetaMark({ stage = 'beta' }: { readonly stage?: Stage }) {
  return (
    <span className="inline-block shrink-0 whitespace-nowrap rounded border border-purple-500/30 bg-purple-500/10 px-1.5 py-0.5 align-middle text-[10px] font-medium uppercase leading-none tracking-wide text-purple-400">
      {WORDS[stage]}
    </span>
  );
}
