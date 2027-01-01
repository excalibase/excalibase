import { lazy } from 'react';
import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { lazyPart } from '../../../utils/lazyPart';
import { holdReload } from '../../../utils/reloadSafety';
import { LazyPart } from './LazyPart';

const wait = <p>Loading</p>;

describe('LazyPart', () => {
  afterEach(() => vi.restoreAllMocks());

  test('shows the fallback while the file is on its way, then the part', async () => {
    let arrive = (): void => undefined;
    const Late = lazy(() => new Promise<{ default: () => React.ReactNode }>((done) => {
      arrive = () => done({ default: () => <p>The part</p> });
    }));

    render(<LazyPart fallback={wait}><Late /></LazyPart>);
    expect(screen.getByText('Loading')).toBeInTheDocument();
    arrive();

    expect(await screen.findByText('The part')).toBeInTheDocument();
  });

  test('a file that cannot be fetched is said, and the rest of the page stays', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const Gone = lazy(() => Promise.reject(new TypeError('Failed to fetch dynamically imported module')));

    render(<><h1>Project</h1><LazyPart fallback={wait}><Gone /></LazyPart></>);

    expect(await screen.findByRole('alert')).toHaveTextContent('could not be shown');
    expect(screen.getByRole('button', { name: 'Reload the page' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Project' })).toBeInTheDocument();
  });

  const gone = () => lazy(() => Promise.reject(new TypeError('Failed to fetch dynamically imported module')));

  test('the reload button asks first while an upload is running', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const reload = vi.fn();
    vi.stubGlobal('location', { ...window.location, reload });
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true);
    const done = holdReload();
    const Gone = gone();
    render(<LazyPart fallback={wait}><Gone /></LazyPart>);
    const button = await screen.findByRole('button', { name: 'Reload the page' });

    button.click();
    expect(reload).not.toHaveBeenCalled();
    button.click();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(confirm).toHaveBeenCalledTimes(2);
    done();
    vi.unstubAllGlobals();
  });

  test('going to another page clears the message', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const Gone = gone();
    const view = render(<LazyPart fallback={wait} resetKey="/a"><Gone /></LazyPart>);
    await screen.findByRole('alert');

    view.rerender(<LazyPart fallback={wait} resetKey="/b"><p>Another page</p></LazyPart>);

    expect(await screen.findByText('Another page')).toBeInTheDocument();
  });

  test('coming back to a page whose file failed asks for the file again', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const load = vi.fn().mockRejectedValueOnce(new TypeError('Failed to fetch')).mockResolvedValue(() => <p>The page</p>);
    const Page = lazyPart(load);
    const view = render(<LazyPart fallback={wait} resetKey="/a"><Page /></LazyPart>);
    await screen.findByRole('alert');
    view.rerender(<LazyPart fallback={wait} resetKey="/b"><p>Another page</p></LazyPart>);

    view.rerender(<LazyPart fallback={wait} resetKey="/a"><Page /></LazyPart>);

    expect(await screen.findByText('The page')).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(2);
  });

  test('a page that fails in the same step as the address changes says so once', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    let drawn = 0;
    const Broken = () => {
      drawn += 1;
      if (drawn > 20) return <p>Drawn again and again</p>;
      throw new Error('broken');
    };
    const view = render(<LazyPart fallback={wait} resetKey="/a"><p>First page</p></LazyPart>);

    view.rerender(<LazyPart fallback={wait} resetKey="/b"><Broken /></LazyPart>);

    expect(await screen.findByRole('alert')).toHaveTextContent('could not be shown');
    expect(screen.queryByText('Drawn again and again')).not.toBeInTheDocument();
    view.rerender(<LazyPart fallback={wait} resetKey="/c"><p>Third page</p></LazyPart>);
    expect(await screen.findByText('Third page')).toBeInTheDocument();
  });
});
