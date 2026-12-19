import { describe, test, expect } from 'vitest';
import { appSizeNote, formatAppSize } from './appSize';

describe('appSizeNote', () => {
  test('says the CPU and memory each app gets on the plan, in vCPU and MiB', () => {
    expect(appSizeNote({ plan: 'FREE', appCpu: '250m', appMemory: '256Mi' } as never)).toBe('Free plan: each app gets 0.25 vCPU · 256 MiB.');
  });

  test('says nothing about size until the plan is known', () => {
    expect(appSizeNote(undefined)).toBeUndefined();
  });
});

describe('formatAppSize', () => {
  test.each([
    ['250m', '256Mi', '0.25 vCPU · 256 MiB'],
    ['500m', '512Mi', '0.5 vCPU · 512 MiB'],
    ['1', '1Gi', '1 vCPU · 1 GiB'],
    ['1500m', '2Gi', '1.5 vCPU · 2 GiB'],
    ['0.5', '512Mi', '0.5 vCPU · 512 MiB'],
    ['2000m', '4096Mi', '2 vCPU · 4096 MiB'],
    ['100m', '64Mi', '0.1 vCPU · 64 MiB'],
  ])('%s and %s read as %s', (cpu, memory, shown) => {
    expect(formatAppSize(cpu, memory)).toBe(shown);
  });

  // A quantity the form cannot read is shown as the platform wrote it, never as a wrong number.
  test.each([
    ['abc', '256Mi', 'abc CPU · 256 MiB'],
    ['250m', '1e3', '0.25 vCPU · 1e3 memory'],
  ])('%s and %s that cannot be read stay as written', (cpu, memory, shown) => {
    expect(formatAppSize(cpu, memory)).toBe(shown);
  });
});
