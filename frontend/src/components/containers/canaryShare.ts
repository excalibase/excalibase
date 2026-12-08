// The canary chooser of the server (apphost.ChooseCanaryCopies, EXC-919), so the page shows the share a canary
// will take before it is saved: copies/(replicas+copies), with the copies that come nearest the asked share, no
// more than the app's own, ties to fewer, and refused more than 15 points away. 0 asks for one copy.
const SLACK = 15;

export type CanaryShare =
  | { readonly copies: number; readonly share: number }
  | { readonly unreachable: true; readonly reachable: readonly number[] };

const shareOf = (replicas: number, copies: number) =>
  Math.floor((200 * copies + replicas + copies) / (2 * (replicas + copies)));

const distance = (replicas: number, copies: number, percent: number) =>
  Math.abs(100 * copies - percent * (replicas + copies));

export function chooseCanaryShare(replicas: number, percent: number): CanaryShare | undefined {
  if (replicas < 1) return undefined;
  if (percent === 0) return { copies: 1, share: shareOf(replicas, 1) };
  let best = 1;
  for (let copies = 2; copies <= replicas; copies++) {
    if (
      distance(replicas, copies, percent) * (replicas + best) <
      distance(replicas, best, percent) * (replicas + copies)
    ) {
      best = copies;
    }
  }
  if (distance(replicas, best, percent) > SLACK * (replicas + best)) {
    return {
      unreachable: true,
      reachable: Array.from({ length: replicas }, (_, i) => shareOf(replicas, i + 1)),
    };
  }
  return { copies: best, share: shareOf(replicas, best) };
}

// What the page says beside the share input, and why a save is refused when the share cannot be reached.
export function canaryShareText(
  replicas: number,
  percent: number,
): { text: string; refusal?: string } | undefined {
  const choice = chooseCanaryShare(replicas, percent);
  if (choice === undefined) return undefined;
  const serving = `${replicas} serving ${replicas === 1 ? 'copy' : 'copies'}`;
  if ('unreachable' in choice) {
    const shares = choice.reachable.map((share) => `${share}%`).join(', ');
    const text = `${percent}% cannot be reached with ${serving}: the shares it can take are ${shares}.`;
    return { text, refusal: `The canary share ${text}` };
  }
  const copies = `${choice.copies} new ${choice.copies === 1 ? 'copy' : 'copies'}`;
  return { text: `About ${choice.share}% of the traffic: ${copies} beside ${replicas}.` };
}
