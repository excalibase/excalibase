import { lazy } from 'react';

// The project-level pages, on the canvas.
export const SdkKeysRoute = lazy(() => import('../components/project/v2/SdkKeysV2').then((m) => ({ default: m.SdkKeysV2 })));
export const VaultRoute = lazy(() => import('../components/project/v2/VaultV2').then((m) => ({ default: m.VaultV2 })));
export const AiToolsRoute = lazy(() => import('../components/project/v2/AiToolsV2').then((m) => ({ default: m.AiToolsV2 })));
export const RealtimeRoute = lazy(() => import('../components/project/v2/RealtimeV2').then((m) => ({ default: m.RealtimeV2 })));
export const ApiRoute = lazy(() => import('../components/project/v2/ApiV2').then((m) => ({ default: m.ApiV2 })));
export const SettingsRoute = lazy(() => import('../components/project/v2/settings/SettingsV2').then((m) => ({ default: m.SettingsV2 })));
export const PerformanceRoute = lazy(() => import('../components/project/v2/monitoring/PerformanceV2').then((m) => ({ default: m.PerformanceV2 })));
export const RequestsRoute = lazy(() => import('../components/project/v2/monitoring/RequestsV2').then((m) => ({ default: m.RequestsV2 })));
export const AlertsRoute = lazy(() => import('../components/project/v2/monitoring/AlertsV2').then((m) => ({ default: m.AlertsV2 })));
