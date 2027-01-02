import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { DialogFrame } from './DialogFrame';

function mount(children: React.ReactNode, props: Partial<React.ComponentProps<typeof DialogFrame>> = {}) {
  const onClose = vi.fn();
  const view = render(
    <>
      <button>behind</button>
      <DialogFrame titleId="t" title="Add a service" onClose={onClose} {...props}>{children}</DialogFrame>
      <button>after</button>
    </>,
  );
  return { onClose, ...view };
}

describe('DialogFrame focus', () => {
  test('starts on the checked radio, not on Close or Back', () => {
    mount(<div><input type="radio" aria-label="one" /><input type="radio" aria-label="two" defaultChecked /></div>, { onBack: () => {} });
    expect(screen.getByRole('radio', { name: 'two' })).toHaveFocus();
  });
  test('without a checked radio it starts on the first field', () => {
    mount(<div><button>x</button><input aria-label="name" /></div>);
    expect(screen.getByLabelText('name')).toHaveFocus();
  });
  test('with no field it starts on a button inside the dialog', () => {
    mount(<button>saved</button>);
    expect(screen.getByRole('dialog')).toContainElement(document.activeElement as HTMLElement);
  });
  test('focus returns to where it was when the dialog closes', () => {
    const trigger = document.createElement('button');
    document.body.append(trigger);
    trigger.focus();
    const { unmount } = mount(<input aria-label="name" />);
    expect(trigger).not.toHaveFocus();
    unmount();
    expect(trigger).toHaveFocus();
    trigger.remove();
  });
});

describe('DialogFrame Tab trap', () => {
  const fields = <div><input aria-label="first" /><input aria-label="last" /></div>;
  test('Tab from the last control wraps to the first, Shift+Tab the other way', async () => {
    const user = userEvent.setup();
    mount(fields);
    const close = screen.getByRole('button', { name: 'Close' });
    screen.getByLabelText('last').focus();
    await user.tab();
    expect(close).toHaveFocus();
    await user.tab({ shift: true });
    expect(screen.getByLabelText('last')).toHaveFocus();
  });
  test('Tab with focus outside the dialog comes back in', async () => {
    const user = userEvent.setup();
    mount(fields);
    screen.getByRole('button', { name: 'after' }).focus();
    await user.tab();
    expect(screen.getByRole('dialog')).toContainElement(document.activeElement as HTMLElement);
    screen.getByRole('button', { name: 'behind' }).focus();
    await user.tab({ shift: true });
    expect(screen.getByRole('dialog')).toContainElement(document.activeElement as HTMLElement);
  });
});

// A step that stays in the page while another is shown: nothing of it may take or hold the focus.
describe('DialogFrame with a hidden step', () => {
  const kept = <div hidden><input aria-label="kept" /><button>kept button</button></div>;
  const shown = <div><button>copy</button><button>done</button></div>;
  test('locked: focus starts on a shown control and Tab goes round the shown ones', async () => {
    const user = userEvent.setup();
    mount(<>{kept}{shown}{kept}</>, { locked: true });
    const copy = screen.getByRole('button', { name: 'copy' });
    const done = screen.getByRole('button', { name: 'done' });
    expect(copy).toHaveFocus();
    await user.tab({ shift: true });
    expect(done).toHaveFocus();
    await user.tab();
    expect(copy).toHaveFocus();
  });
});

describe('DialogFrame closing', () => {
  test('Escape and the close button close it', async () => {
    const user = userEvent.setup();
    const { onClose } = mount(<input aria-label="name" />);
    await user.keyboard('{Escape}');
    await user.click(screen.getByRole('button', { name: 'Close' }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });
  test('locked: Escape does nothing and there is no close button', async () => {
    const user = userEvent.setup();
    const { onClose } = mount(<button>saved</button>, { locked: true });
    await user.keyboard('{Escape}');
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
  });
  test('busy: nothing closes it, and focus is not moved', async () => {
    const user = userEvent.setup();
    const { onClose } = mount(<><input aria-label="one" /><input aria-label="two" /></>, { busy: true });
    screen.getByLabelText('two').focus();
    await user.keyboard('{Escape}');
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    expect(screen.getByLabelText('two')).toHaveFocus();
  });
});
