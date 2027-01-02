import { expect, test } from 'vitest';
import { sourceTexts, withoutComments } from './sourceTexts';

// Only staff can change an organisation's plan, so no help text may offer that as a way out (EXC-1637).
const OFFERS_A_PLAN = /\b(?:moves?|switch|upgrade)\b[^.;]{0,40}\bto (?:a|another)\b[^.;]{0,20}\bplans?\b|change (?:the|your) plan to|upgrade your plan|move to a bigger disk/gi;
const offers = (text: string) => withoutComments(text).replace(/\s+/g, ' ').match(OFFERS_A_PLAN) ?? [];

test('no text in Studio sends a customer to a plan they cannot choose', () => {
  expect(sourceTexts().flatMap(({ file, text }) => offers(text).map((words) => `${file}: ${words}`))).toEqual([]);
});

test.each([
  'delete one, or move to a larger\n  plan.', 'move the project to a plan with more memory', 'the organization moves to a larger plan',
  'Change the plan to change the size.', 'Upgrade your plan to get more.', 'or move to a higher plan',
])('an offer is found: %s', (text) => expect(offers(text)).toHaveLength(1));

test.each([
  '{/* staff move them to a larger plan */}', 'const a = 1; // move to a paid plan', 'Read replicas are part of paid plans.',
  'You cannot change the plan yourself. Write to support.', 'The database moves onto the STANDARD plan and keeps running.',
])('an honest text is left alone: %s', (text) => expect(offers(text)).toHaveLength(0));
