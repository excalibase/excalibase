import { describe, test, expect } from 'vitest';
import { appSizeNote } from './appSize';

describe('appSizeNote', () => {
  test('says the CPU and memory each app gets on the plan, as the platform sizes it', () => {
    expect(appSizeNote({ plan: 'FREE', appCpu: '250m', appMemory: '256Mi' } as never)).toBe('Free plan: each app gets 250m CPU · 256Mi memory.');
  });

  test('says nothing about size until the plan is known', () => {
    expect(appSizeNote(undefined)).toBeUndefined();
  });
});
