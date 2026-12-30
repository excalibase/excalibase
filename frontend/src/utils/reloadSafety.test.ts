import { afterEach, describe, expect, test } from 'vitest';
import { useHeldSecret } from '../stores/held-secret';
import { holdReload, reloadWouldLoseWork, setWritingProbe, watchTyping } from './reloadSafety';

const type = (element: Element) => element.dispatchEvent(new Event('input', { bubbles: true }));
const add = <K extends keyof HTMLElementTagNameMap>(tag: K) => document.body.appendChild(document.createElement(tag));

describe('reloadWouldLoseWork', () => {
  let stop = (): void => undefined;
  afterEach(() => {
    stop();
    document.body.replaceChildren();
    setWritingProbe(() => false);
    useHeldSecret.setState({ holders: [] });
  });

  test('nothing open: a reload loses nothing', () => {
    stop = watchTyping();
    expect(reloadWouldLoseWork()).toBe(false);
  });

  test('a running upload or save counts until it ends', () => {
    let writing = true;
    setWritingProbe(() => writing);
    expect(reloadWouldLoseWork()).toBe(true);
    writing = false;
    expect(reloadWouldLoseWork()).toBe(false);
  });

  test('two holds at once are both counted, and releasing one twice does not free the other', () => {
    const first = holdReload();
    const second = holdReload();
    first();
    first();
    expect(reloadWouldLoseWork()).toBe(true);
    second();
    expect(reloadWouldLoseWork()).toBe(false);
  });

  test.each(['textarea', 'input', 'select', 'div'] as const)('typed text in a %s still on screen counts', (tag) => {
    stop = watchTyping();
    type(add(tag));
    expect(reloadWouldLoseWork()).toBe(true);
  });

  test('a field that is gone no longer counts', () => {
    stop = watchTyping();
    const field = add('textarea');
    type(field);
    field.remove();
    expect(reloadWouldLoseWork()).toBe(false);
  });

  // An editor that handles these itself cancels the browser's own change, so no input event follows.
  test.each(['paste', 'drop', 'cut'])('a %s an editor handles itself counts', (kind) => {
    stop = watchTyping();
    const editor = add('div');
    editor.addEventListener(kind, (event) => {
      event.preventDefault();
      event.stopPropagation();
    });
    editor.dispatchEvent(new Event(kind, { bubbles: true, cancelable: true }));
    expect(reloadWouldLoseWork()).toBe(true);
  });

  test('after watching stops, a paste is not noted', () => {
    watchTyping()();
    add('div').dispatchEvent(new Event('paste', { bubbles: true }));
    expect(reloadWouldLoseWork()).toBe(false);
  });

  test('a secret shown once counts', () => {
    useHeldSecret.getState().hold('key');
    expect(reloadWouldLoseWork()).toBe(true);
  });
});
