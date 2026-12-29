import { lazy, type ReactNode } from 'react';
import { LazyPart } from './components/ui/v2/LazyPart';
import { Routes, Route, Navigate, useLocation } from 'react-router-dom';
import { AuthGuard } from './components/auth/AuthGuard';
import { VaultGuard } from './components/auth/VaultGuard';
import { PlatformLayoutSwitch } from './components/layout/v2/LayoutSwitch';
import { DatabaseRequired } from './components/DatabaseRequired';
import { DatabaseRunning } from './components/DatabaseRunning';
import { FeatureGate } from './components/FeatureGate';
import { SshKeysGate } from './components/sshkeys/SshKeysGate';
import { AdminRouteGuard } from './components/admin/AdminRouteGuard';
import { ProjectNotFoundPage } from './pages/ProjectNotFoundPage';
import { NotFoundPage } from './pages/NotFoundPage';
import { AddDatabaseRoute, NewProjectRoute, NewContainerRoute, NewSiteRoute } from './pages/V2CreateRoutes';
import { SqlEditorRoute, TablesPanelRoute, TablePermissionsRoute, MetricsRoute, BackupsRoute, SchemaRoute } from './pages/V2PanelRoutes';
import { AuthUsersRoute, StorageRoute } from './pages/V2AuthStorageRoutes';
import { AuthSettingsRoute, AdvisorsRoute, LogsRoute, QueryActivityRoute, SlowQueriesRoute } from './pages/V2MonitoringRoutes';
import { AppDetailRoute, SiteDetailRoute, EdgeFunctionsRoute } from './pages/V2ServiceRoutes';
import { SdkKeysRoute, VaultRoute, AiToolsRoute, RealtimeRoute, ApiRoute, SettingsRoute, PerformanceRoute, RequestsRoute, AlertsRoute } from './pages/V2ProjectRoutes';
import { ExtensionsRoute, RolesRoute, RlsRoute, TriggersRoute, TypesRoute, DocumentsRoute, MongoUsersRoute, IndexesRoute, FunctionsRoute, MigrationsRoute, SnapshotsRoute } from './pages/V2MoreRoutes';

// Lazy-loaded pages
const AuthLayoutV2 = lazy(() => import('./components/layout/v2/AuthLayoutV2').then(m => ({ default: m.AuthLayoutV2 })));
const ProjectShell = lazy(() => import('./components/layout/v2/ProjectShell').then(m => ({ default: m.ProjectShell })));
const ProjectServicesPage = lazy(() => import('./pages/ProjectServicesPage').then(m => ({ default: m.ProjectServicesPage })));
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
const InstanceDetailPage = lazy(() => import('./pages/InstanceDetailPage').then(m => ({ default: m.InstanceDetailPage })));
const SetupPage = lazy(() => import('./pages/SetupPage').then(m => ({ default: m.SetupPage })));
const HostMonitoringPage = lazy(() => import('./pages/HostMonitoringPage').then(m => ({ default: m.HostMonitoringPage })));
const AdminUserDetailPage = lazy(() => import('./pages/AdminUserDetailPage').then(m => ({ default: m.AdminUserDetailPage })));
const PlatformAdminPage = lazy(() => import('./pages/PlatformAdminPage').then(m => ({ default: m.PlatformAdminPage })));
const ContainersPage = lazy(() => import('./pages/ContainersPage').then(m => ({ default: m.ContainersPage })));
const ContainerTemplatesPage = lazy(() => import('./pages/ContainerTemplatesPage').then(m => ({ default: m.ContainerTemplatesPage })));
const ContainerFormPage = lazy(() => import('./pages/ContainerFormPage').then(m => ({ default: m.ContainerFormPage })));
const SitesPage = lazy(() => import('./pages/SitesPage').then(m => ({ default: m.SitesPage })));
const ContainerPipelinePage = lazy(() => import('./pages/ContainerPipelinePage').then(m => ({ default: m.ContainerPipelinePage })));
const AccessKeysPage = lazy(() => import('./pages/AccessKeysPage').then(m => ({ default: m.AccessKeysPage })));
const AccountSecurityPage = lazy(() => import('./pages/AccountSecurityPage').then(m => ({ default: m.AccountSecurityPage })));
const SshKeysPage = lazy(() => import('./pages/SshKeysPage').then(m => ({ default: m.SshKeysPage })));
const SshKeyConfirmPage = lazy(() => import('./pages/SshKeyConfirmPage').then(m => ({ default: m.SshKeyConfirmPage })));
const CancelDeletionPage = lazy(() => import('./pages/AccountDeletionPages').then(m => ({ default: m.CancelDeletionPage })));
const ConfirmDeletionPage = lazy(() => import('./pages/AccountDeletionPages').then(m => ({ default: m.ConfirmDeletionPage })));
const DeletionScheduledPage = lazy(() => import('./pages/AccountDeletionPages').then(m => ({ default: m.DeletionScheduledPage })));
const DeleteNowLinkPage = lazy(() => import('./pages/AccountDeleteNowPages').then(m => ({ default: m.DeleteNowLinkPage })));
const EmailChangeConfirmPage = lazy(() => import('./pages/EmailChangeConfirmPage').then(m => ({ default: m.EmailChangeConfirmPage })));
const EmailChangeRevertPage = lazy(() => import('./pages/EmailChangeRevertPage').then(m => ({ default: m.EmailChangeRevertPage })));
const AccountPage = lazy(() => import('./pages/AccountPage').then(m => ({ default: m.AccountPage })));
const OnboardingPage = lazy(() => import('./components/onboarding/OnboardingPage').then(m => ({ default: m.OnboardingPage })));
const ProjectVariablesPage = lazy(() => import('./pages/ProjectVariablesPage').then(m => ({ default: m.ProjectVariablesPage })));
const UsagePage = lazy(() => import('./pages/UsagePage').then(m => ({ default: m.UsagePage })));

// The admin shell's page area has no padding of its own (the console's sidebar runs to its edge); pages that are not the console get theirs here.
function AdminPageFrame({ children }: { readonly children: ReactNode }) {
  return <div className="p-4 md:p-6">{children}</div>;
}

// An address typed by hand leads to the page it means, keeping what it carried.
function LeadTo({ path }: { readonly path: string }) {
  const { search } = useLocation();
  return <Navigate to={{ pathname: path, search }} replace />;
}

function PageLoader() {
  return (
    <div className="flex items-center justify-center h-full">
      <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-purple-500" />
    </div>
  );
}

export default function App() {
  const { pathname } = useLocation();
  return (
    <LazyPart fallback={<PageLoader />} resetKey={pathname}>
      <Routes>
        <Route element={<VaultGuard />}>
          {/* Vault setup wizard — own route under AuthLayout so the branded card frame is reused */}
          <Route element={<AuthLayoutV2 />}>
            <Route path="/setup" element={<SetupPage />} />
          </Route>

          {/* Auth */}
          <Route element={<AuthLayoutV2 />}>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/register" element={<RegisterPage />} />
            <Route path="/signup" element={<LeadTo path="/register" />} />
            <Route path="/sign-up" element={<LeadTo path="/register" />} />
            <Route path="/signin" element={<LeadTo path="/login" />} />
            <Route path="/sign-in" element={<LeadTo path="/login" />} />
            <Route path="/verify-email" element={<VerifyEmailPage />} />
            <Route path="/forgot-password" element={<ForgotPasswordPage />} />
            <Route path="/reset-password" element={<ResetPasswordPage />} />
            <Route path="/email-change/revert" element={<EmailChangeRevertPage />} />
            {/* Outside the guard: signed out, the page keeps its token for the sign-in and comes back. */}
            <Route path="/account/email-change/confirm" element={<EmailChangeConfirmPage />} />
            <Route path="/oauth/complete" element={<OAuthCompletePage />} />
            {/* SSH key mail link (EXC-966): outside the guard, as the email change link is. */}
            <Route path="/account/ssh-keys/confirm" element={<SshKeyConfirmPage />} />
            {/* Account deletion (EXC-989): public, since a pending deletion has ended every session. */}
            <Route path="/account/delete/cancel" element={<CancelDeletionPage />} />
            <Route path="/account/delete/confirm" element={<ConfirmDeletionPage />} />
            <Route path="/account/delete/scheduled" element={<DeletionScheduledPage />} />
            <Route path="/account/delete/now" element={<DeleteNowLinkPage />} />
            {/* A URL no page serves, signed in or out: say so, not a blank page. */}
            <Route path="*" element={<NotFoundPage />} />
          </Route>

          {/* SSH keys (EXC-966): an unknown page while the bastion is off. */}
          <Route element={<SshKeysGate />}>
            <Route element={<AuthGuard />}>
              <Route element={<PlatformLayoutSwitch />}>
                <Route path="/account/ssh-keys" element={<SshKeysPage />} />
              </Route>
            </Route>
          </Route>

          {/* Platform pages */}
          <Route element={<AuthGuard />}>
          <Route element={<PlatformLayoutSwitch />}>
            <Route path="/" element={<DashboardPage />} />
            <Route path="/orgs" element={<OrgsPage />} />
            <Route path="/orgs/:orgId" element={<OrgDetailPage />} />
            <Route path="/instances" element={<InstancesPage />} />
            {/* The list is called Projects, so /projects typed by hand lands on it. */}
            <Route path="/projects" element={<Navigate to="/instances" replace />} />
            <Route path="/projects/:projectId" element={<ProjectContainerPage />} />
            <Route path="/provision" element={<NewProjectRoute />} />
            <Route path="/admin" element={<AdminRouteGuard><PlatformAdminPage /></AdminRouteGuard>} />
            <Route path="/admin/users/:userId" element={<AdminRouteGuard><AdminPageFrame><AdminUserDetailPage /></AdminPageFrame></AdminRouteGuard>} />
            <Route path="/admin/host" element={<AdminRouteGuard><FeatureGate feature="hostmetrics"><AdminPageFrame><HostMonitoringPage /></AdminPageFrame></FeatureGate></AdminRouteGuard>} />
            <Route path="/usage" element={<UsagePage />} />
            <Route path="/account" element={<AccountPage />} />
            <Route path="/account/tokens" element={<AccessKeysPage />} />
            <Route path="/account/security" element={<AccountSecurityPage />} />
          </Route>

          {/* Project-scoped pages */}
          <Route path="/project/:projectId" element={<ProjectShell />}>
            <Route index element={<ProjectServicesPage />} />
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
            {/* A MySQL project's end users and API keys live in its auth database (EXC-1215). */}
            <Route element={<DatabaseRequired mysql />}>
              <Route path="api-keys" element={<SdkKeysRoute />} />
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
            <Route path="onboarding" element={<OnboardingPage />} />
            <Route path="variables" element={<ProjectVariablesPage />} />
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
    </LazyPart>
  );
}
