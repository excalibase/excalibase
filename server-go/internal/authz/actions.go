package authz

// The organisation itself.
const (
	OrgDelete            Action = "org:Delete"
	OrgGet               Action = "org:Get"
	OrgTransferOwnership Action = "org:TransferOwnership"
	OrgUpdate            Action = "org:Update"
)

// Who is a member, and of what.
const (
	IAMCreateServiceAccount    Action = "iam:CreateServiceAccount"
	IAMCreateServiceAccountKey Action = "iam:CreateServiceAccountKey"
	IAMDeleteServiceAccount    Action = "iam:DeleteServiceAccount"
	IAMInviteMember            Action = "iam:InviteMember"
	IAMListMembers             Action = "iam:ListMembers"
	IAMListPolicies            Action = "iam:ListPolicies"
	IAMListServiceAccounts     Action = "iam:ListServiceAccounts"
	IAMManageProjectMembers    Action = "iam:ManageProjectMembers"
	IAMRemoveMember            Action = "iam:RemoveMember"
	IAMRevokeServiceAccountKey Action = "iam:RevokeServiceAccountKey"
	IAMUpdateMember            Action = "iam:UpdateMember"
	IAMWritePolicy             Action = "iam:WritePolicy"
)

// Credits and the plan budget.
const (
	BillingGet Action = "billing:Get"
)

// A project as a whole.
const (
	ProjectCancelDeletion           Action = "project:CancelDeletion"
	ProjectCreate                   Action = "project:Create"
	ProjectDelete                   Action = "project:Delete"
	ProjectEstimate                 Action = "project:Estimate"
	ProjectGet                      Action = "project:Get"
	ProjectGetAccess                Action = "project:GetAccess"
	ProjectList                     Action = "project:List"
	ProjectGetSharedVariables       Action = "project:GetSharedVariables"
	ProjectListAiActivity           Action = "project:ListAiActivity"
	ProjectReadSharedVariableValues Action = "project:ReadSharedVariableValues"
	ProjectRevokeAiToken            Action = "project:RevokeAiToken"
	ProjectRevokeMemberAiToken      Action = "project:RevokeMemberAiToken"
	ProjectSetDeletionProtection    Action = "project:SetDeletionProtection"
	ProjectUpdateSharedVariables    Action = "project:UpdateSharedVariables"
)

// A project's database: its lifecycle, credentials, endpoint and API settings.
const (
	DatabaseAddToProject          Action = "database:AddToProject"
	DatabaseCreate                Action = "database:Create"
	DatabaseCreateLoginRole       Action = "database:CreateLoginRole"
	DatabaseCreateReadLogin       Action = "database:CreateReadLogin"
	DatabaseCreateServiceKey      Action = "database:CreateServiceKey"
	DatabaseCreateSDKKey          Action = "database:CreateSDKKey"
	DatabaseDelete                Action = "database:Delete"
	DatabaseEnableAudit           Action = "database:EnableAudit"
	DatabaseGet                   Action = "database:Get"
	DatabaseOpenSSHTunnel         Action = "database:OpenSSHTunnel"
	DatabaseGetAuditConfig        Action = "database:GetAuditConfig"
	DatabaseGetAuditLogs          Action = "database:GetAuditLogs"
	DatabaseGetCors               Action = "database:GetCors"
	DatabaseGetCredentials        Action = "database:GetCredentials"
	DatabaseGetEndpoint           Action = "database:GetEndpoint"
	DatabaseGetInfo               Action = "database:GetInfo"
	DatabaseGetLogs               Action = "database:GetLogs"
	DatabaseGetPermissions        Action = "database:GetPermissions"
	DatabaseGetRealtime           Action = "database:GetRealtime"
	DatabaseGetSSHTunnel          Action = "database:GetSSHTunnel"
	DatabaseListSDKKeys           Action = "database:ListSDKKeys"
	DatabaseListSecrets           Action = "database:ListSecrets"
	DatabaseMajorUpgrade          Action = "database:MajorUpgrade"
	DatabaseManageReplicas        Action = "database:ManageReplicas"
	DatabasePause                 Action = "database:Pause"
	DatabaseResize                Action = "database:Resize"
	DatabaseRetry                 Action = "database:Retry"
	DatabaseRevokeSDKKey          Action = "database:RevokeSDKKey"
	DatabaseRotateCredentials     Action = "database:RotateCredentials"
	DatabaseRunAdvisors           Action = "database:RunAdvisors"
	DatabaseSetCopies             Action = "database:SetCopies"
	DatabaseSetServerless         Action = "database:SetServerless"
	DatabaseSetFunctionPermission Action = "database:SetFunctionPermission"
	DatabaseSetMaintenanceWindow  Action = "database:SetMaintenanceWindow"
	DatabaseSetParameters         Action = "database:SetParameters"
	DatabaseSetPermission         Action = "database:SetPermission"
	DatabaseSetRealtime           Action = "database:SetRealtime"
	DatabaseSetSSHTunnel          Action = "database:SetSSHTunnel"
	DatabaseTrackFunction         Action = "database:TrackFunction"
	DatabaseWake                  Action = "database:Wake"
	DatabaseUpdateCors            Action = "database:UpdateCors"
	DatabaseUpdateEndpoint        Action = "database:UpdateEndpoint"
)

// Backups, restores and snapshots.
const (
	BackupCopy             Action = "backup:Copy"
	BackupDownloadRetained Action = "backup:DownloadRetained"
	BackupList             Action = "backup:List"
	BackupListRetained     Action = "backup:ListRetained"
	BackupPurge            Action = "backup:Purge"
	BackupRestore          Action = "backup:Restore"
	BackupRestoreRetained  Action = "backup:RestoreRetained"
	BackupSchedule         Action = "backup:Schedule"
	BackupSnapshot         Action = "backup:Snapshot"
	BackupTrigger          Action = "backup:Trigger"
)

// A project's document database.
const (
	DocumentDBDeclareCollections      Action = "documentdb:DeclareCollections"
	DocumentDBListDeclaredCollections Action = "documentdb:ListDeclaredCollections"
	DocumentDBListUsers               Action = "documentdb:ListUsers"
	DocumentDBManageUsers             Action = "documentdb:ManageUsers"
	DocumentDBRead                    Action = "documentdb:Read"
	DocumentDBSetRealtime             Action = "documentdb:SetRealtime"
	DocumentDBWrite                   Action = "documentdb:Write"
)

// What is inside the database: tables, rows and SQL.
const (
	SchemaApplyMigration Action = "schema:ApplyMigration"
	SchemaCheckChange    Action = "schema:CheckChange"
	SchemaExplainSQL     Action = "schema:ExplainSQL"
	SchemaGetAdvisors    Action = "schema:GetAdvisors"
	SchemaImport         Action = "schema:Import"
	SchemaListBackfills  Action = "schema:ListBackfills"
	SchemaListMigrations Action = "schema:ListMigrations"
	SchemaManageRoles    Action = "schema:ManageRoles"
	SchemaRead           Action = "schema:Read"
	SchemaReadRows       Action = "schema:ReadRows"
	SchemaRunBackfill    Action = "schema:RunBackfill"
	SchemaRunDDL         Action = "schema:RunDDL"
	SchemaRunReadOnlySQL Action = "schema:RunReadOnlySQL"
	SchemaRunSQL         Action = "schema:RunSQL"
	SchemaTestConnection Action = "schema:TestConnection"
	SchemaWriteRows      Action = "schema:WriteRows"
)

// Apps and what they run.
const (
	AppBuild                     Action = "app:Build"
	AppCreate                    Action = "app:Create"
	AppDelete                    Action = "app:Delete"
	AppDeploy                    Action = "app:Deploy"
	AppDeployTemplate            Action = "app:DeployTemplate"
	AppGet                       Action = "app:Get"
	AppGetBuild                  Action = "app:GetBuild"
	AppGetDisk                   Action = "app:GetDisk"
	AppGetGit                    Action = "app:GetGit"
	AppGetLogs                   Action = "app:GetLogs"
	AppGetNetwork                Action = "app:GetNetwork"
	AppList                      Action = "app:List"
	AppListBuilds                Action = "app:ListBuilds"
	AppListDeploys               Action = "app:ListDeploys"
	AppListDomains               Action = "app:ListDomains"
	AppListPreviews              Action = "app:ListPreviews"
	AppListRegistryCredentials   Action = "app:ListRegistryCredentials"
	AppListTemplates             Action = "app:ListTemplates"
	AppManageDomains             Action = "app:ManageDomains"
	AppManageGit                 Action = "app:ManageGit"
	AppManagePreviews            Action = "app:ManagePreviews"
	AppManageRegistryCredentials Action = "app:ManageRegistryCredentials"
	AppPause                     Action = "app:Pause"
	AppReadEnvValues             Action = "app:ReadEnvValues"
	AppResizeDisk                Action = "app:ResizeDisk"
	AppRotatePullCredential      Action = "app:RotatePullCredential"
	AppSetNetwork                Action = "app:SetNetwork"
	AppSetPreviewAccess          Action = "app:SetPreviewAccess"
	AppSetPreviewDatabase        Action = "app:SetPreviewDatabase"
	AppSetPreviewVariables       Action = "app:SetPreviewVariables"
	AppSetSecrets                Action = "app:SetSecrets"
	AppUpdate                    Action = "app:Update"
)

// Static sites.
const (
	SiteBuild              Action = "site:Build"
	SiteCreate             Action = "site:Create"
	SiteDelete             Action = "site:Delete"
	SiteDeleteEnv          Action = "site:DeleteEnv"
	SiteDeploy             Action = "site:Deploy"
	SiteGet                Action = "site:Get"
	SiteGetBuild           Action = "site:GetBuild"
	SiteGetEnv             Action = "site:GetEnv"
	SiteGetGit             Action = "site:GetGit"
	SiteGetLimits          Action = "site:GetLimits"
	SiteList               Action = "site:List"
	SiteListBuilds         Action = "site:ListBuilds"
	SiteListDeployTokens   Action = "site:ListDeployTokens"
	SiteListDeploys        Action = "site:ListDeploys"
	SiteListDomains        Action = "site:ListDomains"
	SiteListPreviews       Action = "site:ListPreviews"
	SiteListSecrets        Action = "site:ListSecrets"
	SiteManageDeployTokens Action = "site:ManageDeployTokens"
	SiteManageDomains      Action = "site:ManageDomains"
	SiteManageGit          Action = "site:ManageGit"
	SiteManagePreviews     Action = "site:ManagePreviews"
	SiteRollback           Action = "site:Rollback"
	SiteSetEnv             Action = "site:SetEnv"
	SiteSetPreviewAccess   Action = "site:SetPreviewAccess"
	SiteSetSecrets         Action = "site:SetSecrets"
	SiteUpdate             Action = "site:Update"
)

// Workflows.
const (
	WorkflowCreate     Action = "workflow:Create"
	WorkflowDelete     Action = "workflow:Delete"
	WorkflowGet        Action = "workflow:Get"
	WorkflowGetRun     Action = "workflow:GetRun"
	WorkflowGetRunLogs Action = "workflow:GetRunLogs"
	WorkflowKillRun    Action = "workflow:KillRun"
	WorkflowList       Action = "workflow:List"
	WorkflowListRuns   Action = "workflow:ListRuns"
	WorkflowRun        Action = "workflow:Run"
	WorkflowUpdate     Action = "workflow:Update"
	WorkflowValidate   Action = "workflow:Validate"
)

// Edge functions.
const (
	FunctionApplySchema Action = "function:ApplySchema"
	FunctionDelete      Action = "function:Delete"
	FunctionDeploy      Action = "function:Deploy"
	FunctionGetEgress   Action = "function:GetEgress"
	FunctionGetLogs     Action = "function:GetLogs"
	FunctionInvoke      Action = "function:Invoke"
	FunctionList        Action = "function:List"
	FunctionListSecrets Action = "function:ListSecrets"
	FunctionSetEgress   Action = "function:SetEgress"
	FunctionSetSecrets  Action = "function:SetSecrets"
)

// Buckets and objects.
const (
	StorageCreateAccessKey Action = "storage:CreateAccessKey"
	StorageCreateBucket    Action = "storage:CreateBucket"
	StorageDeleteBucket    Action = "storage:DeleteBucket"
	StorageListAccessKeys  Action = "storage:ListAccessKeys"
	StorageListBuckets     Action = "storage:ListBuckets"
	StorageReadObjects     Action = "storage:ReadObjects"
	StorageRevokeAccessKey Action = "storage:RevokeAccessKey"
	StorageSetBucketAccess Action = "storage:SetBucketAccess"
	StorageWriteObjects    Action = "storage:WriteObjects"
)

// End-user sign-in for a project's own users.
const (
	AuthGetHooks        Action = "auth:GetHooks"
	AuthGetProviders    Action = "auth:GetProviders"
	AuthGetSettings     Action = "auth:GetSettings"
	AuthListEndUsers    Action = "auth:ListEndUsers"
	AuthManageEndUsers  Action = "auth:ManageEndUsers"
	AuthManageHooks     Action = "auth:ManageHooks"
	AuthManageProviders Action = "auth:ManageProviders"
	AuthSetSignUpPolicy Action = "auth:SetSignUpPolicy"
	AuthUpdateSettings  Action = "auth:UpdateSettings"
)

// Metrics, alerts, slow queries and log drains.
const (
	MonitoringCancelQuery       Action = "monitoring:CancelQuery"
	MonitoringEnableSlowQueries Action = "monitoring:EnableSlowQueries"
	MonitoringGetActivity       Action = "monitoring:GetActivity"
	MonitoringGetAlerts         Action = "monitoring:GetAlerts"
	MonitoringGetMetrics        Action = "monitoring:GetMetrics"
	MonitoringGetSlowQueries    Action = "monitoring:GetSlowQueries"
	MonitoringListAlerts        Action = "monitoring:ListAlerts"
	MonitoringListLogDrains     Action = "monitoring:ListLogDrains"
	MonitoringListMetricsKeys   Action = "monitoring:ListMetricsKeys"
	MonitoringManageLogDrains   Action = "monitoring:ManageLogDrains"
	MonitoringManageMetricsKeys Action = "monitoring:ManageMetricsKeys"
	MonitoringResetSlowQueries  Action = "monitoring:ResetSlowQueries"
)

// What a caller does to their own account. Not granted by policy.
const (
	SelfAcceptInvite     Action = "self:AcceptInvite"
	SelfAcceptTerms      Action = "self:AcceptTerms"
	SelfAddSSHKey        Action = "self:AddSSHKey"
	SelfChangeEmail      Action = "self:ChangeEmail"
	SelfChangePassword   Action = "self:ChangePassword"
	SelfChallengeSSHKey  Action = "self:ChallengeSSHKey"
	SelfConfirmSSHKey    Action = "self:ConfirmSSHKey"
	SelfCreateKey        Action = "self:CreateKey"
	SelfCreateOrg        Action = "self:CreateOrg"
	SelfDeleteAccount    Action = "self:DeleteAccount"
	SelfGet              Action = "self:Get"
	SelfGetTrust         Action = "self:GetTrust"
	SelfListKeys         Action = "self:ListKeys"
	SelfListOrgs         Action = "self:ListOrgs"
	SelfListSSHKeys      Action = "self:ListSSHKeys"
	SelfListSessions     Action = "self:ListSessions"
	SelfManageMFA        Action = "self:ManageMFA"
	SelfRevokeKey        Action = "self:RevokeKey"
	SelfRevokeSession    Action = "self:RevokeSession"
	SelfRevokeSSHKey     Action = "self:RevokeSSHKey"
	SelfRotateKey        Action = "self:RotateKey"
	SelfStartTrustVerify Action = "self:StartTrustVerify"
	SelfVerifyEmail      Action = "self:VerifyEmail"
)

// Data that belongs to no tenant.
const (
	CatalogGet Action = "catalog:Get"
)

// Staff actions. A policy can never grant them.
const (
	PlatformDeleteOrg                Action = "platform:DeleteOrg"
	PlatformDeleteProject            Action = "platform:DeleteProject"
	PlatformDismissBehaviourReview   Action = "platform:DismissBehaviourReview"
	PlatformGrantCredits             Action = "platform:GrantCredits"
	PlatformIsolateDatabase          Action = "platform:IsolateDatabase"
	PlatformManageNotices            Action = "platform:ManageNotices"
	PlatformManageSSOProviders       Action = "platform:ManageSSOProviders"
	PlatformManageServiceAccounts    Action = "platform:ManageServiceAccounts"
	PlatformManageSetup              Action = "platform:ManageSetup"
	PlatformManageSigningKeys        Action = "platform:ManageSigningKeys"
	PlatformManageUsers              Action = "platform:ManageUsers"
	PlatformManageVault              Action = "platform:ManageVault"
	PlatformReadConsole              Action = "platform:ReadConsole"
	PlatformReadHostLogs             Action = "platform:ReadHostLogs"
	PlatformReadOperations           Action = "platform:ReadOperations"
	PlatformReadVaultSecret          Action = "platform:ReadVaultSecret"
	PlatformRecreateTenantContainers Action = "platform:RecreateTenantContainers"
	PlatformSetOrgPlan               Action = "platform:SetOrgPlan"
	PlatformSuspendUser              Action = "platform:SuspendUser"
)
