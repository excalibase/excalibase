// What a reload of the page would throw away: an upload or a save that is still running, text typed
// into a field that is still on screen, a secret shown only once. Studio never reloads by itself then.
import { useHeldSecret } from '../stores/held-secret';

let holds = 0;
let writing: () => boolean = () => false;
const typedInto = new Set<Element>();

/** For work that no query mutation covers; returns the function that ends the hold. */
export function holdReload(): () => void {
  holds += 1;
  let ended = false;
  return () => {
    if (ended) return;
    ended = true;
    holds -= 1;
  };
}

/** Tells how to ask whether a save or an upload is running. */
export function setWritingProbe(probe: () => boolean): void {
  writing = probe;
}

const forgetGoneFields = () => {
  for (const field of typedInto) if (!field.isConnected) typedInto.delete(field);
};

// An editor may handle paste, drop and cut itself and cancel the input event that would follow.
const CHANGES = ['input', 'paste', 'drop', 'cut'];

/** Notes every field that is typed or pasted into; returns the function that stops. */
export function watchTyping(doc: Document = document): () => void {
  const note = (event: Event) => {
    forgetGoneFields();
    if (event.target instanceof Element) typedInto.add(event.target);
  };
  for (const kind of CHANGES) doc.addEventListener(kind, note, true);
  return () => {
    for (const kind of CHANGES) doc.removeEventListener(kind, note, true);
    typedInto.clear();
  };
}

export function reloadWouldLoseWork(): boolean {
  forgetGoneFields();
  return holds > 0 || writing() || typedInto.size > 0 || useHeldSecret.getState().holders.length > 0;
}
