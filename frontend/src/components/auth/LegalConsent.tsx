import { isCloud, useDeploymentMode } from '../../hooks/useDeploymentMode';

const link = 'text-purple-400 hover:text-purple-300 transition-colors';

// The terms are those of the hosted service, so a self-hosted install shows nothing.
export function LegalConsent() {
  if (!isCloud(useDeploymentMode())) return null;
  return (
    <p className="m-0 text-center text-xs text-text-tertiary">
      By creating an account you agree to the{' '}
      <a href="https://excalibase.io/terms/" target="_blank" rel="noreferrer" className={link}>Terms</a> and the{' '}
      <a href="https://excalibase.io/acceptable-use/" target="_blank" rel="noreferrer" className={link}>Acceptable Use Policy</a>.
      {' '}Read our <a href="https://excalibase.io/privacy/" target="_blank" rel="noreferrer" className={link}>privacy policy</a>.
    </p>
  );
}
