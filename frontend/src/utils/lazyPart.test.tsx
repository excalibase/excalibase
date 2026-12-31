import { Suspense } from 'react';
import { act, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import { LazyPart } from '../components/ui/v2/LazyPart';
import { forgetPartsForTest, inBackgroundLoad, lazyPart, loadPartsInBackground } from './lazyPart';

const part = (text: string) => () => <p>{text}</p>;
const show = (Part: React.ComponentType) => render(<Suspense fallback={<p>Waiting</p>}><Part /></Suspense>);
const now = () => Promise.resolve();
const stays = new AbortController().signal;

describe('lazyPart', () => {
  beforeEach(() => forgetPartsForTest());

  test('a part already loaded draws at once, with no waiting mark', async () => {
    const Part = lazyPart(() => Promise.resolve(part('Charts')));
    await loadPartsInBackground(now, stays);

    show(Part);

    expect(screen.getByText('Charts')).toBeInTheDocument();
    expect(screen.queryByText('Waiting')).not.toBeInTheDocument();
  });

  test('a part not loaded yet is fetched when first shown', async () => {
    const Part = lazyPart(() => Promise.resolve(part('Charts')));
    show(Part);
    expect(await screen.findByText('Charts')).toBeInTheDocument();
  });

  test('a part keeps what was typed when its file arrives in the background while it is open', async () => {
    const load = vi.fn(() => Promise.resolve(() => <input aria-label="Name" />));
    const Part = lazyPart(load);
    const view = show(Part);
    await userEvent.type(await screen.findByLabelText('Name'), 'abc');

    await act(() => loadPartsInBackground(now, stays));
    view.rerender(<Suspense fallback={<p>Waiting</p>}><Part /></Suspense>);

    expect(screen.getByLabelText('Name')).toHaveValue('abc');
  });

  test('loads one file at a time, and also the parts that a loaded file adds', async () => {
    const order: string[] = [];
    lazyPart(async () => {
      order.push('outer starts');
      lazyPart(async () => { order.push('inner starts'); return part('inner'); });
      await Promise.resolve();
      order.push('outer ends');
      return part('outer');
    });

    await loadPartsInBackground(now, stays);

    expect(order).toEqual(['outer starts', 'outer ends', 'inner starts']);
  });

  test('asked twice at the same moment, every file is fetched once', async () => {
    const load = vi.fn(() => Promise.resolve(part('x')));
    lazyPart(load);
    await Promise.all([loadPartsInBackground(now, stays), loadPartsInBackground(now, stays)]);
    await loadPartsInBackground(now, stays);
    expect(load).toHaveBeenCalledTimes(1);
  });

  test('once the page is left, waits for nothing and fetches nothing more', async () => {
    const page = new AbortController();
    const second = vi.fn(() => Promise.resolve(part('second')));
    lazyPart(() => { page.abort(); return Promise.resolve(part('first')); });
    lazyPart(second);
    const idle = vi.fn(now);
    await loadPartsInBackground(idle, page.signal);
    expect(idle).toHaveBeenCalledTimes(1);
    expect(second).not.toHaveBeenCalled();
  });

  test('fetches nothing when the page is left while the browser is busy', async () => {
    const page = new AbortController();
    const load = vi.fn(() => Promise.resolve(part('x')));
    lazyPart(load);
    await loadPartsInBackground(() => { page.abort(); return now(); }, page.signal);
    expect(load).not.toHaveBeenCalled();
  });

  test('a background load says it is running, stops at a failure, and tries again next time', async () => {
    const seen: boolean[] = [];
    const bad = vi.fn().mockImplementationOnce(() => { seen.push(inBackgroundLoad()); return Promise.reject(new TypeError('offline')); })
      .mockImplementation(() => Promise.resolve(part('back')));
    const after = vi.fn(() => Promise.resolve(part('after')));
    lazyPart(bad);
    lazyPart(after);

    await loadPartsInBackground(now, stays);
    expect(seen).toEqual([true]);
    expect(inBackgroundLoad()).toBe(false);
    expect(after).not.toHaveBeenCalled();

    await loadPartsInBackground(now, stays);
    expect(bad).toHaveBeenCalledTimes(2);
    expect(after).toHaveBeenCalledTimes(1);
  });

  test('a file that never answers does not stop another part from opening', async () => {
    lazyPart(() => new Promise<never>(() => undefined));
    const Other = lazyPart(() => Promise.resolve(part('Other')));
    void loadPartsInBackground(now, stays);

    show(Other);

    expect(await screen.findByText('Other')).toBeInTheDocument();
  });

  test('a part that failed asks for its file again each time it is opened again, and not by itself', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const gone = () => Promise.reject(new TypeError('offline'));
    const load = vi.fn<() => Promise<React.ComponentType>>()
      .mockImplementationOnce(gone).mockImplementationOnce(gone).mockResolvedValue(part('Charts'));
    const Part = lazyPart(load);
    const open = () => render(<LazyPart fallback={<p>Waiting</p>}><Part /></LazyPart>);

    for (const asked of [1, 2]) {
      const view = open();
      expect(await screen.findByRole('alert')).toBeInTheDocument();
      expect(load).toHaveBeenCalledTimes(asked);
      view.unmount();
    }
    open();

    expect(await screen.findByText('Charts')).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(3);
  });

  test('a file that failed after its part was closed is asked for again at the next open', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    let fail = (): void => undefined;
    const load = vi.fn<() => Promise<React.ComponentType>>()
      .mockImplementationOnce(() => new Promise((_, no) => { fail = () => no(new TypeError('offline')); }))
      .mockResolvedValue(part('Charts'));
    const Part = lazyPart(load);
    const open = () => render(<LazyPart fallback={<p>Waiting</p>}><Part /></LazyPart>);
    open().unmount();
    await act(async () => fail());

    open();

    expect(await screen.findByText('Charts')).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(2);
  });
});
