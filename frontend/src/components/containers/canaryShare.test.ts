import { describe, test, expect } from 'vitest';
import { chooseCanaryShare } from './canaryShare';

// The same table as the server's chooser (apphost TestChooseCanaryCopies), so the page never promises a share
// the deploy will not take.
describe('chooseCanaryShare (EXC-919)', () => {
  test.each([
    [1, 50, 1, 50],
    [1, 40, 1, 50],
    [2, 33, 1, 33],
    [2, 50, 2, 50],
    [3, 25, 1, 25],
    [3, 40, 2, 40],
    [3, 33, 2, 40],
    [3, 45, 2, 40],
    [20, 1, 1, 5],
    [20, 50, 20, 50],
    [20, 10, 2, 9],
    [4, 0, 1, 20],
  ])('%i copies at %i%% runs %i new at %i%%', (replicas, percent, copies, share) => {
    expect(chooseCanaryShare(replicas, percent)).toEqual({ copies, share });
  });

  test('a share more than 15 points from any reachable one is refused with the reachable ones', () => {
    expect(chooseCanaryShare(1, 10)).toEqual({ unreachable: true, reachable: [50] });
    expect(chooseCanaryShare(1, 34)).toEqual({ unreachable: true, reachable: [50] });
    expect(chooseCanaryShare(1, 35)).toEqual({ copies: 1, share: 50 });
  });

  test('an app with no copies has no share', () => {
    expect(chooseCanaryShare(0, 25)).toBeUndefined();
  });
});
