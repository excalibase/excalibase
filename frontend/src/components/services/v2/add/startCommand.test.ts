import { describe, expect, test } from 'vitest';
import { parseStartCommand } from './startCommand';

describe('parseStartCommand', () => {
  test('empty means the image default', () => {
    expect(parseStartCommand('')).toEqual({ args: [] });
    expect(parseStartCommand('   ')).toEqual({ args: [] });
  });
  test('splits on whitespace', () => {
    expect(parseStartCommand('node  server.js --port 8080')).toEqual({ args: ['node', 'server.js', '--port', '8080'] });
  });
  test('keeps quoted words together', () => {
    expect(parseStartCommand(`sh -c "echo hi there" 'a b'`)).toEqual({ args: ['sh', '-c', 'echo hi there', 'a b'] });
  });
  test('refuses an unclosed quote', () => {
    expect(parseStartCommand('sh -c "echo')).toEqual({ error: 'Close the quote in the start command.' });
  });
});
