import { ProjectAdvisors } from '../components/advisors/ProjectAdvisors';

type AdvisorsHeader = React.ComponentType<{ readonly actions: React.ReactNode }>;

// The project's checks on either engine (EXC-655).
export function AdvisorsPage() {
  return <AdvisorsView />;
}

// The page with its header supplied by the caller (Studio v2 passes its own heading).
export function AdvisorsView({ Header }: { readonly Header?: AdvisorsHeader }) {
  return <ProjectAdvisors Header={Header} />;
}
