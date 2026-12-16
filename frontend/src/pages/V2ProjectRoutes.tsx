import { lazy } from 'react';
import { flagged } from './flagged';

const SdkKeysPage = lazy(() => import('./SdkKeysPage').then((m) => ({ default: m.SdkKeysPage })));
const VaultPage = lazy(() => import('./VaultPage').then((m) => ({ default: m.VaultPage })));
const ConnectAiToolPage = lazy(() => import('./ConnectAiToolPage').then((m) => ({ default: m.ConnectAiToolPage })));
const RealtimePage = lazy(() => import('./RealtimePage').then((m) => ({ default: m.RealtimePage })));
const ApiInfoPage = lazy(() => import('./ApiInfoPage').then((m) => ({ default: m.ApiInfoPage })));
const SettingsPage = lazy(() => import('./SettingsPage').then((m) => ({ default: m.SettingsPage })));
const PerformancePage = lazy(() => import('./PerformancePage').then((m) => ({ default: m.PerformancePage })));
const RequestsPage = lazy(() => import('./RequestsPage').then((m) => ({ default: m.RequestsPage })));
const AlertsPage = lazy(() => import('./AlertsPage').then((m) => ({ default: m.AlertsPage })));

const SdkKeysV2 = lazy(() => import('../components/project/v2/SdkKeysV2').then((m) => ({ default: m.SdkKeysV2 })));
const VaultV2 = lazy(() => import('../components/project/v2/VaultV2').then((m) => ({ default: m.VaultV2 })));
const AiToolsV2 = lazy(() => import('../components/project/v2/AiToolsV2').then((m) => ({ default: m.AiToolsV2 })));
const RealtimeV2 = lazy(() => import('../components/project/v2/RealtimeV2').then((m) => ({ default: m.RealtimeV2 })));
const ApiV2 = lazy(() => import('../components/project/v2/ApiV2').then((m) => ({ default: m.ApiV2 })));
const SettingsV2 = lazy(() => import('../components/project/v2/settings/SettingsV2').then((m) => ({ default: m.SettingsV2 })));
const PerformanceV2 = lazy(() => import('../components/project/v2/monitoring/PerformanceV2').then((m) => ({ default: m.PerformanceV2 })));
const RequestsV2 = lazy(() => import('../components/project/v2/monitoring/RequestsV2').then((m) => ({ default: m.RequestsV2 })));
const AlertsV2 = lazy(() => import('../components/project/v2/monitoring/AlertsV2').then((m) => ({ default: m.AlertsV2 })));

// The project-level pages on the canvas: with studio_v2 on the URL shows the v2 page, with it off the v1 page stays.
export const SdkKeysRoute = flagged(SdkKeysPage, SdkKeysV2);
export const VaultRoute = flagged(VaultPage, VaultV2);
export const AiToolsRoute = flagged(ConnectAiToolPage, AiToolsV2);
export const RealtimeRoute = flagged(RealtimePage, RealtimeV2);
export const ApiRoute = flagged(ApiInfoPage, ApiV2);
export const SettingsRoute = flagged(SettingsPage, SettingsV2);
export const PerformanceRoute = flagged(PerformancePage, PerformanceV2);
export const RequestsRoute = flagged(RequestsPage, RequestsV2);
export const AlertsRoute = flagged(AlertsPage, AlertsV2);
