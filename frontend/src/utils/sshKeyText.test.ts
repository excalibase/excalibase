import { describe, expect, test } from 'vitest';
import { checkPublicKey, checkSignature, looksPrivate } from './sshKeyText';

const PUB = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLEexampleEXAMPLEexample0123456789ab';

describe('looksPrivate', () => {
  test.each([
    '-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----',
    '-----BEGIN RSA PRIVATE KEY-----',
    '-----BEGIN ENCRYPTED PRIVATE KEY-----',
    '---- BEGIN SSH2 ENCRYPTED PRIVATE KEY ----',
    'PuTTY-User-Key-File-3: ssh-ed25519',
    `${PUB} -----BEGIN OPENSSH PRIVATE KEY-----`,
    'b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW',
  ])('knows a private key: %s', (text) => expect(looksPrivate(text)).toBe(true));
  test('a public key and a signature are not private', () => {
    expect(looksPrivate(PUB)).toBe(false);
    expect(looksPrivate('-----BEGIN SSH SIGNATURE-----\nU1NIU0lH\n-----END SSH SIGNATURE-----')).toBe(false);
  });
});

describe('checkPublicKey', () => {
  test('takes one public key line and keeps the comment out of what is sent', () => {
    expect(checkPublicKey(`  ${PUB} me@laptop \n`)).toEqual({ ok: true, key: PUB, comment: 'me@laptop' });
  });
  test.each([
    ['', 'empty'], ['hello', 'not-public'], [`${PUB}\n${PUB}`, 'not-public'], [`command="x" ${PUB}`, 'not-public'],
    ['-----BEGIN OPENSSH PRIVATE KEY-----', 'private'],
  ])('refuses %j as %s', (text, reason) => expect(checkPublicKey(text)).toEqual({ ok: false, reason }));
});

describe('checkSignature', () => {
  test('takes a whole armored signature only', () => {
    expect(checkSignature('-----BEGIN SSH SIGNATURE-----\nabc\n-----END SSH SIGNATURE-----\n')).toBe(true);
    expect(checkSignature('-----BEGIN SSH SIGNATURE-----\nabc')).toBe(false);
    expect(checkSignature('-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----')).toBe(false);
  });
});
