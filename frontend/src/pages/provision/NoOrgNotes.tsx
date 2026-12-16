import { Link } from 'react-router-dom';

export const linkClass = 'text-accent-primary hover:underline font-medium';

const CREATE_ORG_PATH = '/orgs?new=1';

// What a person with no organization does next: create one where that is offered, else wait for an invite.
export function NoOrgNextStep({ canCreate }: { readonly canCreate: boolean }) {
  if (!canCreate) return <>Ask your admin to invite you to the organization of this install, then come back here.</>;
  return <><Link to={CREATE_ORG_PATH} className={linkClass}>Create an organization</Link>, then come back here.</>;
}

export function NoOrgRequired({ canCreate }: { readonly canCreate: boolean }) {
  if (!canCreate) return <>An organization is required. Ask your admin to invite you to one.</>;
  return <>An organization is required. <Link to={CREATE_ORG_PATH} className={linkClass}>Create an organization</Link> first.</>;
}

