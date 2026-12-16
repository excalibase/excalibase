import { useEffect, useRef, useState } from 'react';
import { V1Marker } from '../components/layout/V1Marker';
import { serverErrorMessage } from '../utils/serverError';
import { useParams, useNavigate } from 'react-router-dom';
import { Settings, Users, Trash2, UserPlus, Shield, ChevronRight, Database, Clock, KeyRound } from 'lucide-react';
import { getOrg, listOrgMembers, inviteOrgMember, removeOrgMember, updateOrgMemberRole, updateOrg, deleteOrg, listPendingInvites, type Org, type OrgMember, type PendingInvite } from '../api/orgs';
import { api } from '../api/client';
import { Button } from '../components/Button';
import { InviteLinkNotice } from '../components/InviteLinkNotice';
import { HeldBackupsSection } from '../components/HeldBackupsSection';
import { useAuthStore } from '../stores/auth-store';
import { useOrgAccess } from '../hooks/useOrgAccess';
import { useFeatureEnabled, useOrgLifecycle, useStudioV2Settling } from '../hooks/useDeploymentMode';
import { OrgV2Page } from './org/OrgV2Page';
import { AccessTab } from '../components/iam/AccessTab';
import { MemberPolicies } from '../components/iam/MemberPolicies';

interface DatabaseInstance {
  projectId: string;
  orgId: string;
  status: string;
  tier: string;
}

const ROLE_COLORS: Record<string, string> = {
  owner: 'bg-yellow-500/20 text-yellow-400',
  admin: 'bg-purple-500/20 text-purple-400',
  developer: 'bg-blue-500/20 text-blue-400',
  viewer: 'bg-gray-500/20 text-gray-400',
};

// Nobody joins an organization without accepting with their own verified address, so an invite is never an add: the
// server answers the same whether or not the address has an account.
const INVITE_HELP = 'The person joins when they accept the invite with their own verified address. They get an e-mail with a link to create an account or sign in; you also get the link, to send yourself.';

function OrgDetailV1() {
  const { orgId } = useParams<{ orgId: string }>();
  const navigate = useNavigate();
  const currentUser = useAuthStore((s) => s.user);

  const [org, setOrg] = useState<Org | null>(null);
  const [members, setMembers] = useState<OrgMember[]>([]);
  const [pendingInvites, setPendingInvites] = useState<PendingInvite[]>([]);
  const [projects, setProjects] = useState<DatabaseInstance[]>([]);
  const [loading, setLoading] = useState(true);
  const [tab, setTab] = useState<'projects' | 'members' | 'settings' | 'access'>('projects');
  // The policy routes need Admin and answer 404 while the feature is off, so neither is asked for otherwise.
  const { enabled: iamFeature } = useFeatureEnabled('iam');
  const [policiesOf, setPoliciesOf] = useState<string | null>(null);

  // Invite state
  const [showInvite, setShowInvite] = useState(false);
  const [inviteEmail, setInviteEmail] = useState('');
  const [inviteRole, setInviteRole] = useState('developer');
  const [inviteError, setInviteError] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  // A fast double click lands twice before the dialog closes.
  const inviting = useRef(false);
  const [issuedInvite, setIssuedInvite] = useState<{ email: string; link: string; emailed: boolean } | null>(null);

  // The server's own answers, so a policy that widens or narrows a role is honoured.
  const { can } = useOrgAccess(orgId);
  const orgLifecycle = useOrgLifecycle();
  const canInvite = can('iam:InviteMember');

  useEffect(() => {
    if (!orgId) return;
    const load = async () => {
      try {
        const [orgData, membersData, invitesData] = await Promise.all([
          getOrg(orgId),
          listOrgMembers(orgId),
          listPendingInvites(orgId).catch(() => [] as PendingInvite[]),
        ]);
        setOrg(orgData);
        setMembers(membersData);
        setPendingInvites(invitesData);

        // Load projects for this org
        try {
          const { data } = await api.get<DatabaseInstance[]>('/provision');
          setProjects(data.filter((p) => p.orgId === orgId));
        } catch {
          setProjects([]);
        }
      } catch (err) {
        setLoadError(serverErrorMessage(err, 'The organization could not be loaded'));
      } finally {
        setLoading(false);
      }
    };
    void load();
  }, [orgId]);

  const loadMembers = async () => {
    if (!orgId) return;
    const [data, invites] = await Promise.all([
      listOrgMembers(orgId),
      listPendingInvites(orgId).catch(() => [] as PendingInvite[]),
    ]);
    setMembers(data);
    setPendingInvites(invites);
  };

  const handleInvite = async () => {
    if (!orgId || !inviteEmail.trim() || inviting.current) return;
    inviting.current = true;
    setInviteError(null);
    try {
      const email = inviteEmail.trim();
      const result = await inviteOrgMember(orgId, email, inviteRole);
      setIssuedInvite(result.status === 'pending' && result.inviteLink ? { email, link: result.inviteLink, emailed: result.emailed === true } : null);
      setShowInvite(false);
      setInviteEmail('');
      // The invite went out; a list that fails to reload is a separate, smaller problem.
      loadMembers().catch((err) => setActionError(serverErrorMessage(err, 'The member list could not be refreshed')));
    } catch (err: unknown) {
      setInviteError(serverErrorMessage(err, 'The invite was not sent'));
    } finally {
      inviting.current = false;
    }
  };

  // Runs a member or organization change, keeping its refusal on screen.
  const attempt = async (action: () => Promise<void>, fallback: string) => {
    setActionError(null);
    try {
      await action();
    } catch (err) {
      setActionError(serverErrorMessage(err, fallback));
    }
  };

  const handleRemoveMember = (userId: string) => {
    if (!orgId) return;
    return attempt(async () => {
      await removeOrgMember(orgId, userId);
      await loadMembers();
    }, 'The member was not removed');
  };

  const handleRoleChange = (userId: string, newRole: string) => {
    if (!orgId) return;
    return attempt(async () => {
      await updateOrgMemberRole(orgId, userId, newRole);
      await loadMembers();
    }, 'The role was not changed');
  };

  const handleDeleteOrg = () => {
    if (!orgId || !confirm('Delete this organization? This cannot be undone, and your account will not get a new free organization afterwards.')) return;
    return attempt(async () => {
      await deleteOrg(orgId);
      navigate('/orgs');
    }, 'The organization was not deleted');
  };


  const showAccess = iamFeature && can('iam:WritePolicy');
  const tabs = showAccess ? (['projects', 'members', 'settings', 'access'] as const) : (['projects', 'members', 'settings'] as const);

  if (loadError && !org) {
    return (
      <p data-testid="org-load-error" role="alert" className="py-16 text-center text-sm text-red-400">{loadError}</p>
    );
  }
  if (loading || !org) {
    return (
      <div className="flex items-center justify-center h-64">
        <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-purple-500" />
      </div>
    );
  }

  return (
    <div className="max-w-4xl mx-auto">
      <div className="flex items-center justify-between mb-6">
        <div>
          <h1 className="text-2xl font-bold text-text-primary">{org.name}</h1>
          <p className="text-sm text-text-secondary mt-1">{org.slug} &middot; {org.tier}</p>
        </div>
      </div>

      {actionError && (
        <p data-testid="org-action-error" role="alert" className="mb-4 text-sm text-red-400">{actionError}</p>
      )}

      {/* Tabs */}
      <div className="flex gap-1 mb-6 border-b border-border-primary">
        {tabs.map((t) => (
          <button
            key={t}
            onClick={() => setTab(t)}
            className={`px-4 py-2 text-sm font-medium border-b-2 transition-colors ${
              tab === t
                ? 'border-purple-500 text-purple-400'
                : 'border-transparent text-text-secondary hover:text-text-primary'
            }`}
          >
            {t === 'projects' && <Database className="w-4 h-4 inline mr-1.5" />}
            {t === 'members' && <Users className="w-4 h-4 inline mr-1.5" />}
            {t === 'settings' && <Settings className="w-4 h-4 inline mr-1.5" />}
            {t === 'access' && <KeyRound className="w-4 h-4 inline mr-1.5" />}
            {t.charAt(0).toUpperCase() + t.slice(1)}
          </button>
        ))}
      </div>

      {/* Projects tab */}
      {tab === 'projects' && (
        <div>
          {can('project:Create') && (
            <div className="mb-4">
              <Button onClick={() => navigate('/provision')} className="flex items-center gap-2">
                <Database className="w-4 h-4" /> New Project
              </Button>
            </div>
          )}
          {projects.length === 0 ? (
            <div className="text-center py-12 bg-surface-card border border-border-primary rounded-lg">
              <Database className="w-10 h-10 text-text-tertiary mx-auto mb-2" />
              <p className="text-text-secondary">No projects yet</p>
            </div>
          ) : (
            <div className="space-y-2">
              {projects.map((p) => (
                <button
                  key={p.projectId}
                  onClick={() => navigate(`/project/${p.projectId}`)}
                  className="w-full flex items-center gap-4 p-4 bg-surface-card border border-border-primary rounded-lg hover:border-purple-500/50 transition-colors text-left group"
                >
                  <Database className="w-5 h-5 text-green-400" />
                  <div className="flex-1">
                    <span className="font-medium text-text-primary">{p.projectId}</span>
                    <span className="ml-2 text-xs text-text-tertiary">{p.status}</span>
                  </div>
                  <ChevronRight className="w-5 h-5 text-text-tertiary group-hover:text-text-secondary" />
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      {/* Members tab */}
      {tab === 'members' && (
        <div>
          {canInvite && (
            <div className="mb-4">
              <Button onClick={() => setShowInvite(!showInvite)} className="flex items-center gap-2">
                <UserPlus className="w-4 h-4" /> Invite Member
              </Button>
            </div>
          )}

          {showInvite && (
            <div className="mb-4 p-4 bg-surface-card border border-border-primary rounded-lg space-y-3">
              <h3 className="font-semibold text-text-primary text-sm">Invite Member by Email</h3>
              {inviteError && (
                <div data-testid="invite-error" className="px-3 py-2 rounded bg-red-500/10 border border-red-500/30 text-red-400 text-sm">
                  {inviteError}
                </div>
              )}
              <div className="flex gap-2">
                <input
                  type="email"
                  value={inviteEmail}
                  onChange={(e) => setInviteEmail(e.target.value)}
                  placeholder="user@example.com"
                  className="flex-1 px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm placeholder:text-text-tertiary"
                />
                <select
                  value={inviteRole}
                  onChange={(e) => setInviteRole(e.target.value)}
                  className="px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm"
                >
                  <option value="admin">Admin</option>
                  <option value="developer">Developer</option>
                  <option value="viewer">Viewer</option>
                </select>
                <Button onClick={handleInvite} disabled={!inviteEmail.trim()}>Invite</Button>
              </div>
              <p className="text-xs text-text-tertiary">{INVITE_HELP}</p>
            </div>
          )}

          {issuedInvite && (
            <div className="mb-4">
              <InviteLinkNotice email={issuedInvite.email} link={issuedInvite.link} emailed={issuedInvite.emailed} />
            </div>
          )}

          <div className="space-y-1">
            {members.map((m) => (
              <div key={m.userId}>
              <div className="flex items-center gap-3 p-3 bg-surface-card border border-border-primary rounded-lg">
                <div className="w-8 h-8 rounded-full bg-purple-500/20 flex items-center justify-center text-sm font-medium text-purple-400">
                  {m.username.charAt(0).toUpperCase()}
                </div>
                <div className="flex-1 min-w-0">
                  <div className="font-medium text-text-primary text-sm">{m.username}</div>
                  <div className="text-xs text-text-tertiary">{m.email}</div>
                </div>
                <span className={`px-2 py-0.5 rounded text-xs font-medium ${ROLE_COLORS[m.role] || ROLE_COLORS.viewer}`}>
                  <Shield className="w-3 h-3 inline mr-1" />{m.role}
                </span>
                {showAccess && (
                  <button
                    type="button"
                    aria-label={`Policies for ${m.username}`}
                    aria-expanded={policiesOf === m.userId}
                    onClick={() => setPoliciesOf(policiesOf === m.userId ? null : m.userId)}
                    className="px-2 py-1 text-xs text-text-secondary hover:text-text-primary border border-border-primary rounded"
                  >
                    Policies
                  </button>
                )}
                {(can('iam:UpdateMember') || can('iam:RemoveMember')) && m.role !== 'owner' && m.userId !== currentUser?.id && (
                  <div className="flex items-center gap-1">
                    {can('iam:UpdateMember') && <select
                      value={m.role}
                      aria-label={`Role for ${m.username}`}
                      onChange={(e) => handleRoleChange(m.userId, e.target.value)}
                      className="px-2 py-1 bg-bg-secondary border border-border-primary rounded text-xs text-text-primary"
                    >
                      <option value="admin">Admin</option>
                      <option value="developer">Developer</option>
                      <option value="viewer">Viewer</option>
                    </select>}
                    {can('iam:RemoveMember') && <button
                      onClick={() => handleRemoveMember(m.userId)}
                      className="p-1 text-text-tertiary hover:text-red-400 transition-colors"
                      title="Remove member"
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>}
                  </div>
                )}
              </div>
              {showAccess && policiesOf === m.userId && <MemberPolicies orgId={org.id} userId={m.userId} />}
              </div>
            ))}
          </div>

          {/* Pending invites */}
          {pendingInvites.length > 0 && (
            <div className="mt-4">
              <h4 className="text-sm font-medium text-text-secondary mb-2 flex items-center gap-1">
                <Clock className="w-4 h-4" /> Pending Invites ({pendingInvites.length})
              </h4>
              <div className="space-y-1">
                {pendingInvites.map((inv) => (
                  <div key={inv.id} className="flex items-center gap-3 p-3 bg-surface-card border border-yellow-500/20 rounded-lg">
                    <div className="w-8 h-8 rounded-full bg-yellow-500/20 flex items-center justify-center text-sm font-medium text-yellow-400">
                      ?
                    </div>
                    <div className="flex-1 min-w-0">
                      <div className="font-medium text-text-primary text-sm">{inv.email}</div>
                      <div className="text-xs text-text-tertiary">Waiting for the invite link to be used</div>
                    </div>
                    <span className="px-2 py-0.5 rounded text-xs font-medium bg-yellow-500/20 text-yellow-400">
                      pending &middot; {inv.role}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      {/* Access tab */}
      {tab === 'access' && showAccess && <AccessTab orgId={org.id} />}

      {/* Settings tab */}
      {tab === 'settings' && can('org:Update') && (
        <div className="space-y-6">
          <div className="p-4 bg-surface-card border border-border-primary rounded-lg space-y-3">
            <h3 className="font-semibold text-text-primary">Organization Settings</h3>
            {currentUser?.role === 'platform_admin' ? (
              <div>
                <label htmlFor="org-tier-select" className="block text-sm text-text-secondary mb-1">Tier</label>
                <select
                  id="org-tier-select"
                  value={org.tier}
                  onChange={(e) => {
                    const tier = e.target.value;
                    return attempt(async () => setOrg(await updateOrg(org.id, { tier })), 'The tier was not changed');
                  }}
                  className="px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm"
                >
                  <option value="FREE">Free</option>
                  <option value="STANDARD">Standard</option>
                  <option value="ENTERPRISE">Enterprise</option>
                </select>
              </div>
            ) : (
              <p className="text-sm text-text-secondary">
                Plan: <span data-testid="org-plan" className="text-text-primary">{org.tier}</span>
              </p>
            )}
          </div>

          <HeldBackupsSection orgId={org.id} />

          {can('org:Delete') && orgLifecycle.offered && <div className="p-4 bg-red-500/5 border border-red-500/20 rounded-lg">
            <h3 className="font-semibold text-red-400 mb-2">Danger Zone</h3>
            <p className="text-sm text-text-secondary mb-3">
              Deleting this organization will remove all associated data. This action cannot be undone.
            </p>
            <Button onClick={handleDeleteOrg} className="bg-red-500 hover:bg-red-600 text-white">
              <Trash2 className="w-4 h-4 inline mr-1" /> Delete Organization
            </Button>
          </div>}
        </div>
      )}
    </div>
  );
}

// The organization page: with studio_v2 the console's Access (IAM) and Organization settings pages, else the tabbed page.
export function OrgDetailPage() {
  const { enabled, loading } = useStudioV2Settling();
  if (loading) return <div className="flex items-center justify-center h-64"><div className="animate-spin rounded-full h-8 w-8 border-b-2 border-purple-500" /></div>;
  return enabled ? <OrgV2Page /> : <V1Marker name="OrgDetailV1"><OrgDetailV1 /></V1Marker>;
}
