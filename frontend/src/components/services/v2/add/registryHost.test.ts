import { describe, expect, test } from 'vitest';
import { imageRegistry, loginProblem } from './registryHost';

describe('imageRegistry', () => {
  test.each([
    ['ghcr.io/acme/api:1.4', 'ghcr.io'],
    ['registry.example.com:5000/a/b:1', 'registry.example.com:5000'],
    ['nginx:1.27', 'docker.io'],
    ['acme/api:1', 'docker.io'],
    ['localhost/app:1', 'localhost'],
    ['', ''],
  ])('%s -> %s', (image, host) => expect(imageRegistry(image)).toBe(host));
});

describe('loginProblem', () => {
  test('a public image needs no login', () => expect(loginProblem('public', 'ghcr.io/a/b:1')).toBeUndefined());
  test('a saved login must be the image registry', () => {
    expect(loginProblem('ghcr.io', 'ghcr.io/a/b:1')).toBeUndefined();
    expect(loginProblem('ghcr.io', 'docker.io/a/b:1')).toBe('This login is for ghcr.io, but the image is on docker.io.');
  });
});
