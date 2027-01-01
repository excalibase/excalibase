// The platform writes every time as RFC 3339 with a zone. A string without one
// is read by the browser as local time, so it is off by the viewer's offset
// and nobody notices; refuse it instead and show nothing.
const ZONED = /(?:Z|[+-]\d{2}:?\d{2})$/i;
const UNKNOWN = 'unknown';
const warned = new Set<string>();

export function parseInstant(value: string | number | null | undefined): number {
  if (typeof value === 'number') return value;
  if (!value) return Number.NaN;
  if (!ZONED.test(value)) {
    if (!warned.has(value)) {
      warned.add(value);
      console.warn(`Ignoring a time with no zone: ${value}`);
    }
    return Number.NaN;
  }
  return Date.parse(value);
}

const UTC_IN_TEXT = /\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z\b/g;
const TO_THE_SECOND: Intl.DateTimeFormatOptions = { year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: '2-digit', second: '2-digit', timeZoneName: 'short' };

// A sentence of the server with its UTC times in the viewer's zone, which is named, to the second. The time fields take
// local time: a UTC time read in the sentence and typed there is another moment, hours off (EXC-1603).
export const withLocalTimes = (text: string): string =>
  text.replace(UTC_IN_TEXT, (time) => {
    const at = new Date(time);
    return Number.isNaN(at.getTime()) ? time : at.toLocaleString(undefined, TO_THE_SECOND);
  });

type InstantStyle = 'datetime' | 'date' | 'time';

// The one way a time reaches the screen: the viewer's zone, or "unknown" when
// the value cannot be read, never "Invalid Date".
export function formatInstant(value: string | number | null | undefined, style: InstantStyle = 'datetime'): string {
  const at = new Date(parseInstant(value));
  if (Number.isNaN(at.getTime())) return UNKNOWN;
  if (style === 'date') return at.toLocaleDateString();
  return style === 'time' ? at.toLocaleTimeString() : at.toLocaleString();
}
