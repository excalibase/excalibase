import type { FunctionEgress } from '../api/functionEgress';
import type { EdgeFile } from '../types/edgefn';

// The imports a function's runtime fetches over the network, as the server reads them when it is deployed.
const REMOTE = /(?:\bfrom|\bimport)\s*\(?\s*["']((?:npm:|jsr:|https?:\/\/)[^"']+)["']/g;
// What the bundler drops before the server looks: comments on a line of their own, and imports of types only.
const DROPPED = /^\s*\/\/.*$|\b(?:import|export)\s+type\s[^;"']*?\bfrom\s*["'][^"']*["']/gm;

const hostOf = (spec: string): string => {
  if (spec.startsWith('npm:')) return 'registry.npmjs.org';
  if (spec.startsWith('jsr:')) return 'jsr.io';
  return URL.canParse(spec) ? new URL(spec).hostname : '';
};

export const remoteImports = (files: readonly EdgeFile[]): string[] =>
  [...new Set(files.flatMap((file) => [...file.content.replace(DROPPED, '').matchAll(REMOTE)].map((match) => match[1])))];

// The entries carry their port (the server pins 443); "*.example.com:443" is the subdomains of example.com.
const reaches = (hosts: readonly string[], host: string): boolean =>
  hosts.some((entry) => entry === `${host}:443` || (entry.startsWith('*.') && `${host}:443`.endsWith(entry.slice(1))));

// The imports a deploy would refuse, each with the host to allow. None where the server does not check imports.
export function importsToAllow(imports: readonly string[], egress: FunctionEgress | undefined): { readonly spec: string; readonly host: string }[] {
  const builtIn = egress?.builtInImports;
  if (!egress || !builtIn) return [];
  return imports.map((spec) => ({ spec, host: hostOf(spec) }))
    .filter(({ spec, host }) => host !== '' && !builtIn.includes(spec) && !reaches(egress.effectiveHosts, host));
}
