import type { Engine } from '../../../pages/provision/provisionModel';

export type Start = 'empty' | 'postgres' | 'mysql' | 'documentdb' | 'image' | 'site';

// A project starts with one thing; the image and the site start empty and open their Add service dialog next.
const ENGINE_OF: Record<Start, Engine> = {
  empty: 'NONE', image: 'NONE', site: 'NONE', postgres: 'POSTGRESQL', mysql: 'MYSQL', documentdb: 'DOCUMENTDB',
};

export const engineOf = (start: Start): Engine => ENGINE_OF[start];

const LANDING: Partial<Record<Start, string>> = { image: '/containers/new', site: '/sites/new' };

export const landingOf = (start: Start) => (projectId: string): string => `/project/${projectId}${LANDING[start] ?? ''}`;
