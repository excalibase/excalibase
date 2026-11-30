import { lazy, Suspense } from 'react';
import { Routes, Route } from 'react-router-dom';
import { AuthLayout } from './components/layout/AuthLayout';
import { AuthGuard } from './components/auth/AuthGuard';
import { VaultGuard } from './components/auth/VaultGuard';
import { PlatformLayoutSwitch, ProjectLayoutSwitch } from './components/layout/v2/LayoutSwitch';
import { DatabaseRequired } from './components/DatabaseRequired';
import { DatabaseRunning } from './components/DatabaseRunning';
import { FeatureGate } from './components/FeatureGate';
import { ProjectIndex } from './components/layout/v2/ProjectIndex';
import { AdminRouteGuard } from './components/admin/AdminRouteGuard';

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
const AddDatabasePage = lazy(() => import('./pages/AddDatabasePage').then(m => ({ default: m.AddDatabasePage })));
const InstanceDetailPage = lazy(() => import('./pages/InstanceDetailPage').then(m => ({ default: m.InstanceDetailPage })));
const ProvisionPage = lazy(() => import('./pages/ProvisionPage').then(m => ({ default: m.ProvisionPage })));
const SqlEditorPage = lazy(() => import('./pages/SqlEditorPage').then(m => ({ default: m.SqlEditorPage })));
const TablesPage = lazy(() => import('./pages/TablesPage').then(m => ({ default: m.TablesPage })));
const TablePermissionsPage = lazy(() => import('./pages/TablePermissionsPage').then(m => ({ default: m.TablePermissionsPage })));
const FunctionsPage = lazy(() => import('./pages/FunctionsPage').then(m => ({ default: m.FunctionsPage })));
const ExtensionsPage = lazy(() => import('./pages/ExtensionsPage').then(m => ({ default: m.ExtensionsPage })));
const RolesPage = lazy(() => import('./pages/RolesPage').then(m => ({ default: m.RolesPage })));
const RlsPage = lazy(() => import('./pages/RlsPage').then(m => ({ default: m.RlsPage })));
const AuthUsersRoute = lazy(() => import('./pages/V2AuthStorageRoutes').then(m => ({ default: m.AuthUsersRoute })));
const AuthSettingsPage = lazy(() => import('./pages/AuthSettingsPage').then(m => ({ default: m.AuthSettingsPage })));
const AuthSessionsRoute = lazy(() => import('./pages/V2AuthStorageRoutes').then(m => ({ default: m.AuthSessionsRoute })));
const EdgeFunctionsPage = lazy(() => import('./pages/EdgeFunctionsPage').then(m => ({ default: m.EdgeFunctionsPage })));
const ApiInfoPage = lazy(() => import('./pages/ApiInfoPage').then(m => ({ default: m.ApiInfoPage })));
const RealtimePage = lazy(() => import('./pages/RealtimePage').then(m => ({ default: m.RealtimePage })));
const MetricsPage = lazy(() => import('./pages/MetricsPage').then(m => ({ default: m.MetricsPage })));
const PerformancePage = lazy(() => import('./pages/PerformancePage').then(m => ({ default: m.PerformancePage })));
const AlertsPage = lazy(() => import('./pages/AlertsPage').then(m => ({ default: m.AlertsPage })));
const BackupsPage = lazy(() => import('./pages/BackupsPage').then(m => ({ default: m.BackupsPage })));
const SnapshotsPage = lazy(() => import('./pages/SnapshotsPage').then(m => ({ default: m.SnapshotsPage })));
const MigrationsPage = lazy(() => import('./pages/MigrationsPage').then(m => ({ default: m.MigrationsPage })));
const SettingsPage = lazy(() => import('./pages/SettingsPage').then(m => ({ default: m.SettingsPage })));
const VaultPage = lazy(() => import('./pages/VaultPage').then(m => ({ default: m.VaultPage })));
const SetupPage = lazy(() => import('./pages/SetupPage').then(m => ({ default: m.SetupPage })));
const SchemaDesignerPage = lazy(() => import('./pages/SchemaDesignerPage').then(m => ({ default: m.SchemaDesignerPage })));
const TriggersPage = lazy(() => import('./pages/TriggersPage').then(m => ({ default: m.TriggersPage })));
const DocumentsPage = lazy(() => import('./pages/DocumentsPage').then(m => ({ default: m.DocumentsPage })));
const MongoUsersPage = lazy(() => import('./pages/MongoUsersPage').then(m => ({ default: m.MongoUsersPage })));
const IndexesPage = lazy(() => import('./pages/IndexesPage').then(m => ({ default: m.IndexesPage })));
const TypesPage = lazy(() => import('./pages/TypesPage').then(m => ({ default: m.TypesPage })));
const AdvisorsPage = lazy(() => import('./pages/AdvisorsPage').then(m => ({ default: m.AdvisorsPage })));
const LogExplorerPage = lazy(() => import('./pages/LogExplorerPage').then(m => ({ default: m.LogExplorerPage })));
const RequestsPage = lazy(() => import('./pages/RequestsPage').then(m => ({ default: m.RequestsPage })));
const SlowQueriesPage = lazy(() => import('./pages/SlowQueriesPage').then(m => ({ default: m.SlowQueriesPage })));
const HostMonitoringPage = lazy(() => import('./pages/HostMonitoringPage').then(m => ({ default: m.HostMonitoringPage })));
const AdminUserDetailPage = lazy(() => import('./pages/AdminUserDetailPage').then(m => ({ default: m.AdminUserDetailPage })));
const PlatformAdminPage = lazy(() => import('./pages/PlatformAdminPage').then(m => ({ default: m.PlatformAdminPage })));
const ContainersPage = lazy(() => import('./pages/ContainersPage').then(m => ({ default: m.ContainersPage })));
const ContainerTemplatesPage = lazy(() => import('./pages/ContainerTemplatesPage').then(m => ({ default: m.ContainerTemplatesPage })));
const ContainerFormPage = lazy(() => import('./pages/ContainerFormPage').then(m => ({ default: m.ContainerFormPage })));
const ContainerDetailPage = lazy(() => import('./pages/ContainerDetailPage').then(m => ({ default: m.ContainerDetailPage })));
const SitesPage = lazy(() => import('./pages/SitesPage').then(m => ({ default: m.SitesPage })));
const SiteFormPage = lazy(() => import('./pages/SiteFormPage').then(m => ({ default: m.SiteFormPage })));
const SiteDetailPage = lazy(() => import('./pages/SiteDetailPage').then(m => ({ default: m.SiteDetailPage })));
const ContainerPipelinePage = lazy(() => import('./pages/ContainerPipelinePage').then(m => ({ default: m.ContainerPipelinePage })));
const ConnectAiToolPage = lazy(() => import('./pages/ConnectAiToolPage').then(m => ({ default: m.ConnectAiToolPage })));
const SdkKeysPage = lazy(() => import('./pages/SdkKeysPage').then(m => ({ default: m.SdkKeysPage })));
const AccessTokensPage = lazy(() => import('./pages/AccessTokensPage').then(m => ({ default: m.AccessTokensPage })));
const AccountSecurityPage = lazy(() => import('./pages/AccountSecurityPage').then(m => ({ default: m.AccountSecurityPage })));
const AccountPage = lazy(() => import('./pages/AccountPage').then(m => ({ default: m.AccountPage })));
const ProjectVariablesPage = lazy(() => import('./pages/ProjectVariablesPage').then(m => ({ default: m.ProjectVariablesPage })));
const UsagePage = lazy(() => import('./pages/UsagePage').then(m => ({ default: m.UsagePage })));
const StorageRoute = lazy(() => import('./pages/V2AuthStorageRoutes').then(m => ({ default: m.StorageRoute })));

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
          <Route element={<AuthLayout />}>
            <Route path="/setup" element={<SetupPage />} />
          </Route>

          {/* Auth */}
          <Route element={<AuthLayout />}>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/register" element={<RegisterPage />} />
            <Route path="/verify-email" element={<VerifyEmailPage />} />
            <Route path="/forgot-password" element={<ForgotPasswordPage />} />
            <Route path="/reset-password" element={<ResetPasswordPage />} />
            <Route path="/oauth/complete" element={<OAuthCompletePage />} />
          </Route>

          {/* Platform pages */}
          <Route element={<AuthGuard />}>
          <Route element={<PlatformLayoutSwitch />}>
            <Route path="/" element={<DashboardPage />} />
            <Route path="/orgs" element={<OrgsPage />} />
            <Route path="/orgs/:orgId" element={<OrgDetailPage />} />
            <Route path="/instances" element={<InstancesPage />} />
            <Route path="/provision" element={<ProvisionPage />} />
            <Route path="/admin" element={<AdminRouteGuard><PlatformAdminPage /></AdminRouteGuard>} />
            <Route path="/admin/users/:userId" element={<AdminRouteGuard><FeatureGate feature="studio_v2"><AdminUserDetailPage /></FeatureGate></AdminRouteGuard>} />
            <Route path="/admin/host" element={<AdminRouteGuard><FeatureGate feature="hostmetrics"><HostMonitoringPage /></FeatureGate></AdminRouteGuard>} />
            <Route path="/usage" element={<FeatureGate feature="studio_v2"><UsagePage /></FeatureGate>} />
            <Route path="/account" element={<FeatureGate feature="studio_v2"><AccountPage /></FeatureGate>} />
            <Route path="/account/tokens" element={<AccessTokensPage />} />
            <Route path="/account/security" element={<AccountSecurityPage />} />
          </Route>

          {/* Project-scoped pages */}
          <Route path="/project/:projectId" element={<ProjectLayoutSwitch />}>
            <Route index element={<ProjectIndex />} />
            <Route path="database/add" element={<AddDatabasePage />} />
            {/* Pages that work on the project's database: a project created
                without one gets a notice instead (EXC-426). */}
            {/* Engine-aware pages: they work on MySQL projects too (ADR 0041). */}
            <Route element={<DatabaseRequired mysql />}>
              {/* Pages that connect to the database: only an ACTIVE project's
                  is served, so other states say why (EXC-555). */}
              <Route element={<DatabaseRunning />}>
                <Route path="sql" element={<SqlEditorPage />} />
                <Route path="schema" element={<SchemaDesignerPage />} />
                <Route path="database/tables" element={<TablesPage />} />
                <Route path="database/tables/:schema/:table/permissions" element={<TablePermissionsPage />} />
                <Route path="database/functions" element={<FunctionsPage />} />
                <Route path="database/indexes" element={<IndexesPage />} />
                <Route path="monitoring/slow-queries" element={<FeatureGate feature="slowqueries"><SlowQueriesPage /></FeatureGate>} />
              </Route>
            </Route>
            {/* Postgres-only until the advisors feature checks MySQL too (EXC-655). */}
            <Route element={<DatabaseRequired mysqlFeature="advisors" />}>
              <Route element={<DatabaseRunning />}>
                <Route path="database/advisors" element={<AdvisorsPage />} />
              </Route>
            </Route>
            <Route element={<DatabaseRequired />}>
              <Route element={<DatabaseRunning />}>
                <Route path="database/extensions" element={<ExtensionsPage />} />
                <Route path="database/roles" element={<RolesPage />} />
                <Route path="database/rls" element={<RlsPage />} />
                <Route path="database/triggers" element={<TriggersPage />} />
                <Route path="database/types" element={<TypesPage />} />
                <Route path="database/documents" element={<DocumentsPage />} />
                <Route path="database/mongo-users" element={<MongoUsersPage />} />
                {/* Authentication: end users live in the project's database */}
                <Route path="auth/users" element={<AuthUsersRoute />} />
                <Route path="auth/sessions" element={<AuthSessionsRoute />} />
                <Route path="realtime" element={<RealtimePage />} />
                <Route path="monitoring/performance" element={<PerformancePage />} />
                <Route path="operations/migrations" element={<MigrationsPage />} />
              </Route>
              {/* Read from the platform, so they work in any state. */}
              <Route path="database/overview" element={<InstanceDetailPage />} />
              <Route path="auth/settings" element={<AuthSettingsPage />} />
              <Route path="api-keys" element={<SdkKeysPage />} />
              <Route path="api" element={<ApiInfoPage />} />
              <Route path="operations/snapshots" element={<SnapshotsPage />} />
            </Route>
            {/* Backups (EXC-586), logs and metrics (EXC-653) work on MySQL projects too. */}
            <Route element={<DatabaseRequired mysql />}>
              <Route path="operations/backups" element={<BackupsPage />} />
              <Route path="monitoring/metrics" element={<MetricsPage />} />
              <Route path="monitoring/logs" element={<LogExplorerPage />} />
              <Route path="monitoring/requests" element={<FeatureGate feature="requestmetrics"><RequestsPage /></FeatureGate>} />
            </Route>
            {/* Containers */}
            <Route path="containers" element={<ContainersPage />} />
            <Route path="containers/new" element={<ContainerFormPage />} />
            <Route path="containers/templates" element={<ContainerTemplatesPage />} />
            <Route path="containers/:appId" element={<ContainerDetailPage />} />
            <Route path="containers/:appId/edit" element={<ContainerFormPage />} />
            <Route path="containers/:appId/pipeline" element={<FeatureGate feature="pipeline"><ContainerPipelinePage /></FeatureGate>} />
            {/* Sites (EXC-353): each page explains itself when the server has Sites off */}
            <Route path="sites" element={<SitesPage />} />
            <Route path="sites/new" element={<SiteFormPage />} />
            <Route path="sites/:siteId" element={<SiteDetailPage />} />
            {/* Edge Functions */}
            <Route path="edge-functions" element={<EdgeFunctionsPage />} />
            {/* Storage */}
            <Route path="storage" element={<StorageRoute />} />
            <Route path="variables" element={<FeatureGate feature="studio_v2"><ProjectVariablesPage /></FeatureGate>} />
            <Route path="ai-tools" element={<FeatureGate feature="mcp"><ConnectAiToolPage /></FeatureGate>} />
            <Route path="monitoring/alerts" element={<AlertsPage />} />
            {/* Settings */}
            <Route path="vault" element={<VaultPage />} />
            <Route path="settings" element={<SettingsPage />} />
          </Route>
        </Route>
        </Route>
      </Routes>
    </Suspense>
  );
}
