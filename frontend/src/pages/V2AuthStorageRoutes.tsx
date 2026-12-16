import { lazy } from 'react';

export const AuthUsersRoute = lazy(() => import('../components/auth/v2/AuthUsersV2').then((m) => ({ default: m.AuthUsersV2 })));
export const StorageRoute = lazy(() => import('../components/storage/v2/StorageV2').then((m) => ({ default: m.StorageV2 })));
