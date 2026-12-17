import { lazy, Suspense, type ReactNode } from 'react';
import { Routes, Route } from 'react-router-dom';
import { AuthGuard } from './components/auth/AuthGuard';
import { VaultGuard } from './components/auth/VaultGuard';
import { AuthLayoutSwitch, PlatformLayoutSwitch, ProjectLayoutSwitch } from './components/layout/v2/LayoutSwitch';
import { DatabaseRequired } from './components/DatabaseRequired';
import { DatabaseRunning } from './components/DatabaseRunning';
import { FeatureGate } from './components/FeatureGate';
import { ProjectIndex } from './components/layout/v2/ProjectIndex';
import { AdminRouteGuard } from './components/admin/AdminRouteGuard';
import { ProjectNotFoundPage } from './pages/ProjectNotFoundPage';

// Lazy-loaded pages
const LoginPage = lazy(() => import('./pages/LoginPage').then(m => ({ default: m.LoginPage })));
const RegisterPage = lazy(() => import('./pages/RegisterPage').then(m => ({ default: m.RegisterPage })));
const VerifyEmailPage = lazy(() => import('./pages/VerifyEmailPage').then(m => ({ default: m.VerifyEmailPage })));
const OAuthCompletePage = lazy(() => import('./pages/OAuthCompletePage').then(m => ({ default: m.OAuthCompletePage })));
const ForgotPasswordPage = lazy(() => import('./pages/ForgotPasswordPage').then(m => ({ default: m.ForgotPasswordPage })));
const ResetPasswordPage = lazy(() => import('./pages/ResetPasswordPage').then(m => ({ default: m.ResetPasswordPage })));
const DashboardPage = lazy(() => import('./pages/DashboardPage').then(m => ({ default: m.DashboardPage })));
const OrgsPage = lazy(() => import('./pages/OrgsPage').then(m => ({ default: m.OrgsPage })));
const OrgDetailPage = lazy(() => import('./pages/OrgDetailPage').then(m => ({ default: m.OrgDetailPage })));
const InstancesPage = lazy(() => import('./pages/InstancesPage').then(m => ({ default: m.InstancesPage })));
const ProjectContainerPage = lazy(() => import('./pages/ProjectContainerPage').then(m => ({ default: m.ProjectContainerPage })));
const AddDatabaseRoute = lazy(() => import('./pages/V2CreateRoutes').then(m => ({ default: m.AddDatabaseRoute })));
const InstanceDetailPage = lazy(() => import('./pages/InstanceDetailPage').then(m => ({ default: m.InstanceDetailPage })));
const NewProjectRoute = lazy(() => import('./pages/V2CreateRoutes').then(m => ({ default: m.NewProjectRoute })));
const SqlEditorRoute = lazy(() => import('./pages/V2PanelRoutes').then(m => ({ default: m.SqlEditorRoute })));
const TablesPanelRoute = lazy(() => import('./pages/V2PanelRoutes').then(m => ({ default: m.TablesPanelRoute })));
const TablePermissionsRoute = lazy(() => import('./pages/V2PanelRoutes').then(m => ({ default: m.TablePermissionsRoute })));
const AuthUsersRoute = lazy(() => import('./pages/V2AuthStorageRoutes').then(m => ({ default: m.AuthUsersRoute })));
const AuthSettingsRoute = lazy(() => import('./pages/V2MonitoringRoutes').then(m => ({ default: m.AuthSettingsRoute })));
const MetricsRoute = lazy(() => import('./pages/V2PanelRoutes').then(m => ({ default: m.MetricsRoute })));
const BackupsRoute = lazy(() => import('./pages/V2PanelRoutes').then(m => ({ default: m.BackupsRoute })));
const SetupPage = lazy(() => import('./pages/SetupPage').then(m => ({ default: m.SetupPage })));
const SchemaRoute = lazy(() => import('./pages/V2PanelRoutes').then(m => ({ default: m.SchemaRoute })));
const AdvisorsRoute = lazy(() => import('./pages/V2MonitoringRoutes').then(m => ({ default: m.AdvisorsRoute })));
const LogsRoute = lazy(() => import('./pages/V2MonitoringRoutes').then(m => ({ default: m.LogsRoute })));
const QueryActivityRoute = lazy(() => import('./pages/V2MonitoringRoutes').then(m => ({ default: m.QueryActivityRoute })));
const SlowQueriesRoute = lazy(() => import('./pages/V2MonitoringRoutes').then(m => ({ default: m.SlowQueriesRoute })));
const HostMonitoringPage = lazy(() => import('./pages/HostMonitoringPage').then(m => ({ default: m.HostMonitoringPage })));
const AdminUserDetailPage = lazy(() => import('./pages/AdminUserDetailPage').then(m => ({ default: m.AdminUserDetailPage })));
const PlatformAdminPage = lazy(() => import('./pages/PlatformAdminPage').then(m => ({ default: m.PlatformAdminPage })));
const ContainersPage = lazy(() => import('./pages/ContainersPage').then(m => ({ default: m.ContainersPage })));
const ContainerTemplatesPage = lazy(() => import('./pages/ContainerTemplatesPage').then(m => ({ default: m.ContainerTemplatesPage })));
const NewContainerRoute = lazy(() => import('./pages/V2CreateRoutes').then(m => ({ default: m.NewContainerRoute })));
const ContainerFormPage = lazy(() => import('./pages/ContainerFormPage').then(m => ({ default: m.ContainerFormPage })));
const AppDetailRoute = lazy(() => import('./pages/V2ServiceRoutes').then(m => ({ default: m.AppDetailRoute })));
const SitesPage = lazy(() => import('./pages/SitesPage').then(m => ({ default: m.SitesPage })));
const NewSiteRoute = lazy(() => import('./pages/V2CreateRoutes').then(m => ({ default: m.NewSiteRoute })));
const SiteDetailRoute = lazy(() => import('./pages/V2ServiceRoutes').then(m => ({ default: m.SiteDetailRoute })));
const EdgeFunctionsRoute = lazy(() => import('./pages/V2ServiceRoutes').then(m => ({ default: m.EdgeFunctionsRoute })));
const ContainerPipelinePage = lazy(() => import('./pages/ContainerPipelinePage').then(m => ({ default: m.ContainerPipelinePage })));
const AccessKeysPage = lazy(() => import('./pages/AccessKeysPage').then(m => ({ default: m.AccessKeysPage })));
const AccountSecurityPage = lazy(() => import('./pages/AccountSecurityPage').then(m => ({ default: m.AccountSecurityPage })));
const CancelDeletionPage = lazy(() => import('./pages/AccountDeletionPages').then(m => ({ default: m.CancelDeletionPage })));
const ConfirmDeletionPage = lazy(() => import('./pages/AccountDeletionPages').then(m => ({ default: m.ConfirmDeletionPage })));
const DeletionScheduledPage = lazy(() => import('./pages/AccountDeletionPages').then(m => ({ default: m.DeletionScheduledPage })));
const EmailChangeConfirmPage = lazy(() => import('./pages/EmailChangeConfirmPage').then(m => ({ default: m.EmailChangeConfirmPage })));
const EmailChangeRevertPage = lazy(() => import('./pages/EmailChangeRevertPage').then(m => ({ default: m.EmailChangeRevertPage })));
const AccountPage = lazy(() => import('./pages/AccountPage').then(m => ({ default: m.AccountPage })));
const OnboardingPage = lazy(() => import('./components/onboarding/OnboardingPage').then(m => ({ default: m.OnboardingPage })));
const ProjectVariablesPage = lazy(() => import('./pages/ProjectVariablesPage').then(m => ({ default: m.ProjectVariablesPage })));
const UsagePage = lazy(() => import('./pages/UsagePage').then(m => ({ default: m.UsagePage })));
const SdkKeysRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.SdkKeysRoute })));
const VaultRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.VaultRoute })));
const AiToolsRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.AiToolsRoute })));
const RealtimeRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.RealtimeRoute })));
const ApiRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.ApiRoute })));
const SettingsRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.SettingsRoute })));
const PerformanceRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.PerformanceRoute })));
const RequestsRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.RequestsRoute })));
const AlertsRoute = lazy(() => import('./pages/V2ProjectRoutes').then(m => ({ default: m.AlertsRoute })));
const ExtensionsRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.ExtensionsRoute })));
const RolesRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.RolesRoute })));
const RlsRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.RlsRoute })));
const TriggersRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.TriggersRoute })));
const TypesRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.TypesRoute })));
const DocumentsRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.DocumentsRoute })));
const MongoUsersRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.MongoUsersRoute })));
const IndexesRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.IndexesRoute })));
const FunctionsRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.FunctionsRoute })));
const MigrationsRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.MigrationsRoute })));
const SnapshotsRoute = lazy(() => import('./pages/V2MoreRoutes').then(m => ({ default: m.SnapshotsRoute })));
const StorageRoute = lazy(() => import('./pages/V2AuthStorageRoutes').then(m => ({ default: m.StorageRoute })));

// The admin shell's page area has no padding of its own (the console's sidebar runs to its edge); pages that are not the console get theirs here.
function AdminPageFrame({ children }: { readonly children: ReactNode }) {
  return <div className="p-4 md:p-6">{children}</div>;
}

function PageLoader() {
  return (
    <div className="flex items-center justify-center h-full">
      <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-purple-500" />
    </div>
  );
}

export default function App() {
  return (
    <Suspense fallback={<PageLoader />}>
      <Routes>
        <Route element={<VaultGuard />}>
          {/* Vault setup wizard — own route under AuthLayout so the branded card frame is reused */}
          <Route element={<AuthLayoutSwitch />}>
            <Route path="/setup" element={<SetupPage />} />
          </Route>

          {/* Auth */}
          <Route element={<AuthLayoutSwitch />}>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/register" element={<RegisterPage />} />
            <Route path="/verify-email" element={<VerifyEmailPage />} />
            <Route path="/forgot-password" element={<ForgotPasswordPage />} />
            <Route path="/reset-password" element={<ResetPasswordPage />} />
            <Route path="/email-change/revert" element={<EmailChangeRevertPage />} />
            {/* Outside the guard: signed out, the page keeps its token for the sign-in and comes back. */}
            <Route path="/account/email-change/confirm" element={<EmailChangeConfirmPage />} />
            <Route path="/oauth/complete" element={<OAuthCompletePage />} />
            {/* Account deletion (EXC-989): public, since a pending deletion has ended every session. */}
            <Route path="/account/delete/cancel" element={<CancelDeletionPage />} />
            <Route path="/account/delete/confirm" element={<ConfirmDeletionPage />} />
            <Route path="/account/delete/scheduled" element={<DeletionScheduledPage />} />
          </Route>

          {/* Platform pages */}
          <Route element={<AuthGuard />}>
          <Route element={<PlatformLayoutSwitch />}>
            <Route path="/" element={<DashboardPage />} />
            <Route path="/orgs" element={<OrgsPage />} />
            <Route path="/orgs/:orgId" element={<OrgDetailPage />} />
            <Route path="/instances" element={<InstancesPage />} />
            <Route path="/projects/:projectId" element={<ProjectContainerPage />} />
            <Route path="/provision" element={<NewProjectRoute />} />
            <Route path="/admin" element={<AdminRouteGuard><PlatformAdminPage /></AdminRouteGuard>} />
            <Route path="/admin/users/:userId" element={<AdminRouteGuard><FeatureGate feature="studio_v2"><AdminPageFrame><AdminUserDetailPage /></AdminPageFrame></FeatureGate></AdminRouteGuard>} />
            <Route path="/admin/host" element={<AdminRouteGuard><FeatureGate feature="hostmetrics"><AdminPageFrame><HostMonitoringPage /></AdminPageFrame></FeatureGate></AdminRouteGuard>} />
            <Route path="/usage" element={<FeatureGate feature="studio_v2"><UsagePage /></FeatureGate>} />
            <Route path="/account" element={<FeatureGate feature="studio_v2"><AccountPage /></FeatureGate>} />
            <Route path="/account/tokens" element={<AccessKeysPage />} />
            <Route path="/account/security" element={<AccountSecurityPage />} />
          </Route>

          {/* Project-scoped pages */}
          <Route path="/project/:projectId" element={<ProjectLayoutSwitch />}>
            <Route index element={<ProjectIndex />} />
            <Route path="database/add" element={<AddDatabaseRoute />} />
            {/* Pages that work on the project's database: a project created
                without one gets a notice instead (EXC-426). */}
            {/* Engine-aware pages: they work on MySQL projects too (ADR 0041). */}
            <Route element={<DatabaseRequired mysql />}>
              {/* Pages that connect to the database: only an ACTIVE project's
                  is served, so other states say why (EXC-555). */}
              <Route element={<DatabaseRunning />}>
                <Route path="sql" element={<SqlEditorRoute />} />
                <Route path="schema" element={<SchemaRoute />} />
                <Route path="database/tables" element={<TablesPanelRoute />} />
                <Route path="database/tables/:schema/:table/permissions" element={<TablePermissionsRoute />} />
                <Route path="database/functions" element={<FunctionsRoute />} />
                <Route path="database/indexes" element={<IndexesRoute />} />
                <Route path="monitoring/activity" element={<QueryActivityRoute />} />
                <Route path="monitoring/slow-queries" element={<SlowQueriesRoute />} />
              </Route>
            </Route>
            <Route element={<DatabaseRequired mysql />}>
              <Route element={<DatabaseRunning />}>
                <Route path="database/advisors" element={<AdvisorsRoute />} />
              </Route>
            </Route>
            <Route element={<DatabaseRequired />}>
              <Route element={<DatabaseRunning />}>
                <Route path="database/extensions" element={<ExtensionsRoute />} />
                <Route path="database/roles" element={<RolesRoute />} />
                <Route path="database/rls" element={<RlsRoute />} />
                <Route path="database/triggers" element={<TriggersRoute />} />
                <Route path="database/types" element={<TypesRoute />} />
                <Route path="database/documents" element={<DocumentsRoute />} />
                <Route path="database/mongo-users" element={<MongoUsersRoute />} />
                {/* Authentication: end users live in the project's database */}
                <Route path="auth/users" element={<AuthUsersRoute />} />
                <Route path="realtime" element={<RealtimeRoute />} />
                <Route path="monitoring/performance" element={<PerformanceRoute />} />
                <Route path="operations/migrations" element={<MigrationsRoute />} />
              </Route>
              {/* Read from the platform, so they work in any state. */}
              <Route path="database/overview" element={<InstanceDetailPage />} />
              <Route path="auth/settings" element={<AuthSettingsRoute />} />
              <Route path="api-keys" element={<SdkKeysRoute />} />
              <Route path="api" element={<ApiRoute />} />
              <Route path="operations/snapshots" element={<SnapshotsRoute />} />
            </Route>
            {/* Backups (EXC-586), logs and metrics (EXC-653) work on MySQL projects too. */}
            <Route element={<DatabaseRequired mysql />}>
              <Route path="operations/backups" element={<BackupsRoute />} />
              <Route path="monitoring/metrics" element={<MetricsRoute />} />
              <Route path="monitoring/logs" element={<LogsRoute />} />
              <Route path="monitoring/requests" element={<RequestsRoute />} />
            </Route>
            {/* Containers */}
            <Route path="containers" element={<ContainersPage />} />
            <Route path="containers/new" element={<NewContainerRoute />} />
            <Route path="containers/templates" element={<ContainerTemplatesPage />} />
            <Route path="containers/:appId" element={<AppDetailRoute />} />
            <Route path="containers/:appId/edit" element={<ContainerFormPage />} />
            <Route path="containers/:appId/pipeline" element={<ContainerPipelinePage />} />
            {/* Sites (EXC-353): each page explains itself when the server has Sites off */}
            <Route path="sites" element={<SitesPage />} />
            <Route path="sites/new" element={<NewSiteRoute />} />
            <Route path="sites/:siteId" element={<SiteDetailRoute />} />
            {/* Edge Functions */}
            <Route path="edge-functions" element={<EdgeFunctionsRoute />} />
            {/* Storage */}
            <Route path="storage" element={<StorageRoute />} />
            <Route path="onboarding" element={<FeatureGate feature="studio_v2"><OnboardingPage /></FeatureGate>} />
            <Route path="variables" element={<FeatureGate feature="studio_v2"><ProjectVariablesPage /></FeatureGate>} />
            <Route path="ai-tools" element={<AiToolsRoute />} />
            <Route path="monitoring/alerts" element={<AlertsRoute />} />
            {/* Settings */}
            <Route path="vault" element={<VaultRoute />} />
            <Route path="settings" element={<SettingsRoute />} />
            {/* A project path no page serves: say so inside the layout, not a blank page. */}
            <Route path="*" element={<ProjectNotFoundPage />} />
          </Route>
        </Route>
        </Route>
      </Routes>
    </Suspense>
  );
}
