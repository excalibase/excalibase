import { useSupportEmail } from '../../hooks/useDeploymentMode';

const LINK = 'text-purple-400 hover:underline';

// A mailto link to the server's own SUPPORT_EMAIL; nothing where the install names no address.
// `lead` is a sentence that comes before the link and is dropped with it.
export function SupportLink({ lead }: { readonly lead?: string }) {
  const supportEmail = useSupportEmail();
  if (!supportEmail) return null;
  const link = <a href={`mailto:${supportEmail}`} className={LINK}>Contact support</a>;
  return lead ? <p className="text-xs text-text-secondary">{lead} {link}</p> : link;
}
